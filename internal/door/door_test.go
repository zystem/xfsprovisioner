package door

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tests run the test binary itself as the "rsync": with XFSP_DOOR_HELPER set it
// does not run the tests but plays a child. Modes: echo (copy stdin to stdout and
// print its arguments first), stubborn (ignore the end of the input and sleep).
func TestMain(m *testing.M) {
	switch os.Getenv("XFSP_DOOR_HELPER") {
	case "echo":
		_, _ = os.Stdout.WriteString("ARGS " + strings.Join(os.Args[1:], " ") + "\n")
		for _, a := range os.Args[1:] {
			if c, ok := strings.CutPrefix(a, "--config="); ok {
				b, _ := os.ReadFile(c) //nolint:gosec // G304: the test reads a file that it made in its own temporary directory
				_, _ = os.Stdout.WriteString("CONF " + strings.ReplaceAll(string(b), "\n", "|") + "\n")
			}
		}
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "push":
		// What Push passes to rsync: print the arguments and the door variables, then fail when asked.
		_, _ = os.Stdout.WriteString("ARGS " + strings.Join(os.Args[1:], "\x1f") + "\n")
		_, _ = os.Stdout.WriteString("ENV " + os.Getenv(EnvAddr) + " " + os.Getenv(EnvPin) + " " + os.Getenv(EnvTokenFile) + " " + os.Getenv(EnvVolume) + "\n")
		if os.Getenv("XFSP_PUSH_FAIL") != "" {
			_, _ = os.Stderr.WriteString("agent rsh: the door answered \"BUSY\"\n")
			os.Exit(5)
		}
		os.Exit(0)
	case "stubborn":
		_, _ = io.Copy(io.Discard, os.Stdin)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type fakeReviewer struct {
	id  Identity
	err error
}

func (f fakeReviewer) Review(context.Context, string) (Identity, error) { return f.id, f.err }

type rig struct {
	addr, pin, tokenFile string
	srv                  *Server
	conf                 string
}

func start(t *testing.T, mode string, srv *Server) *rig {
	t.Helper()
	t.Setenv("XFSP_DOOR_HELPER", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	srv.RsyncPath, srv.TempDir = exe, dir
	cert, pin, err := NewCertificate(time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := Listen("127.0.0.1:0", cert)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("a-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &rig{addr: ln.Addr().String(), pin: pin, tokenFile: tok, srv: srv, conf: dir}
}

func (r *rig) cfg() DialConfig {
	return DialConfig{Addr: r.addr, PinSHA256: r.pin, TokenFile: r.tokenFile, Volume: "pvc-1", Timeout: 5 * time.Second}
}

func allow(path string) Authorize {
	return func(context.Context, Request) (Session, error) { return Session{Path: path}, nil }
}

func TestSessionBridgesTheConnectionToRsync(t *testing.T) {
	in := t.TempDir()
	r := start(t, "echo", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: allow(in)})
	conn, br, err := Dial(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	rd := bufio.NewReader(br)
	args, _ := rd.ReadString('\n')
	if !strings.HasPrefix(args, "ARGS --server --daemon --config=") || !strings.HasSuffix(args, " .\n") {
		t.Fatalf("arguments: %q", args)
	}
	conf, _ := rd.ReadString('\n')
	for _, want := range []string{"use chroot = yes|", "write only = yes|", "numeric ids = yes|", "[move]|  path = " + in + "|", "filter = -x user.xfsprovisioner.*|"} {
		if !strings.Contains(conf, want) {
			t.Errorf("the module configuration lacks %q: %q", want, conf)
		}
	}
	io := func(s string) string {
		_, _ = conn.Write([]byte(s))
		got, _ := rd.ReadString('\n')
		return got
	}
	if got := io("hello\n"); got != "hello\n" {
		t.Fatalf("echo: %q", got)
	}
	_ = conn.Close()
	// The configuration file is removed when the session ends.
	deadline := time.Now().Add(3 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join(r.conf, "rsyncd-*.conf"))
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("configuration files left: %v", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRefusals(t *testing.T) {
	in := t.TempDir()
	good := Identity{Node: "n1"}
	tests := []struct {
		name string
		srv  *Server
		dial func(*DialConfig)
		want string
	}{
		{"a token the API server refuses", &Server{Reviewer: fakeReviewer{err: errors.New("no")}, Authorize: allow(in)}, nil, "REFUSED"},
		{"a sender the policy refuses", &Server{Reviewer: fakeReviewer{id: good}, Authorize: func(context.Context, Request) (Session, error) {
			return Session{}, errors.New("wrong node")
		}}, nil, "REFUSED"},
		{"a relative path", &Server{Reviewer: fakeReviewer{id: good}, Authorize: allow("incoming")}, nil, "REFUSED"},
		{"a path with a newline", &Server{Reviewer: fakeReviewer{id: good}, Authorize: allow("/data/a\nuse chroot = no")}, nil, "REFUSED"},
		{"the root", &Server{Reviewer: fakeReviewer{id: good}, Authorize: allow("/")}, nil, "REFUSED"},
		{"an unclean path", &Server{Reviewer: fakeReviewer{id: good}, Authorize: allow("/data/../etc")}, nil, "REFUSED"},
		{"another certificate", &Server{Reviewer: fakeReviewer{id: good}, Authorize: allow(in)}, func(c *DialConfig) { c.PinSHA256 = strings.Repeat("0", 64) }, "not the pinned one"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := start(t, "echo", tc.srv)
			cfg := r.cfg()
			if tc.dial != nil {
				tc.dial(&cfg)
			}
			conn, _, err := Dial(context.Background(), cfg)
			if err == nil {
				_ = conn.Close()
				t.Fatal("the door let the sender in")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q, want %q", err, tc.want)
			}
		})
	}
}

func TestOneSessionForEachDirectory(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	var which atomic.Value
	which.Store(a)
	r := start(t, "echo", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: func(context.Context, Request) (Session, error) {
		return Session{Path: which.Load().(string)}, nil
	}})
	c1, _, err := Dial(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Dial(context.Background(), r.cfg()); err == nil || !strings.Contains(err.Error(), "BUSY") {
		t.Fatalf("the second session on the same directory: %v", err)
	}
	which.Store(b)
	c2, _, err := Dial(context.Background(), r.cfg())
	if err != nil {
		t.Fatalf("a session on another directory: %v", err)
	}
	_ = c2.Close()
	_ = c1.Close()
	which.Store(a)
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, _, err := Dial(context.Background(), r.cfg())
		if err == nil {
			_ = c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the directory was not released: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRsyncThatIgnoresTheEndIsKilled(t *testing.T) {
	in := t.TempDir()
	r := start(t, "stubborn", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: allow(in), Grace: 300 * time.Millisecond})
	conn, _, err := Dial(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, _, err := Dial(context.Background(), r.cfg())
		if err == nil {
			_ = c.Close()
			return // the module was released, so the child was killed
		}
		if time.Now().After(deadline) {
			t.Fatalf("a child that ignores the end of input holds the directory: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestSessionHasATimeLimit(t *testing.T) {
	in := t.TempDir()
	r := start(t, "stubborn", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: allow(in), MaxSession: 300 * time.Millisecond})
	conn, br, err := Dial(context.Background(), r.cfg())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := br.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the session was not ended by the limit: %v", err)
	}
}

func TestRshCopiesBothWays(t *testing.T) {
	in := t.TempDir()
	r := start(t, "echo", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: allow(in)})
	pr, pw := io.Pipe()
	var out strings.Builder
	done := make(chan error, 1)
	go func() { done <- Rsh(context.Background(), r.cfg(), pr, &out) }()
	_, _ = pw.Write([]byte("one\ntwo\n"))
	_ = pw.Close() // rsync closes its input at the end: the door must see it and the child must end
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Rsh did not return after the input ended")
	}
	if !strings.HasSuffix(out.String(), "one\ntwo\n") {
		t.Fatalf("output: %q", out.String())
	}
}

func TestDialRefusesAWrongTokenFile(t *testing.T) {
	if _, _, err := Dial(context.Background(), DialConfig{Addr: "127.0.0.1:1", TokenFile: filepath.Join(t.TempDir(), "none")}); err == nil {
		t.Fatal("no error for a missing token file")
	}
}

func TestCheckPath(t *testing.T) {
	for _, ok := range []string{"/data/x", "/var/mnt/logs/scratch/app_pvc_uid"} {
		if err := checkPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "x", "/", "/a/", "/a/../b", "/a//b", "/a\x00b", "/a b\n", "/a[b]", "/a#b", "/a;b"} {
		if checkPath(bad) == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestRshFromEnv(t *testing.T) {
	in := t.TempDir()
	r := start(t, "echo", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1"}}, Authorize: allow(in)})
	env := map[string]string{EnvAddr: r.addr, EnvPin: r.pin, EnvTokenFile: r.tokenFile, EnvVolume: "pvc-1"}
	var out strings.Builder
	if err := RshFromEnv(context.Background(), func(k string) string { return env[k] }, strings.NewReader("x\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "x\n") {
		t.Fatalf("output: %q", out.String())
	}
	for _, k := range []string{EnvAddr, EnvPin, EnvTokenFile, EnvVolume} {
		e := map[string]string{EnvAddr: "a", EnvPin: "b", EnvTokenFile: "c", EnvVolume: "d"}
		delete(e, k)
		err := RshFromEnv(context.Background(), func(k string) string { return e[k] }, strings.NewReader(""), io.Discard)
		if err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("without %s: %v", k, err)
		}
	}
}

func TestTheVolumeReachesThePolicy(t *testing.T) {
	in := t.TempDir()
	got := make(chan Request, 1)
	r := start(t, "echo", &Server{Reviewer: fakeReviewer{id: Identity{Node: "n1", ServiceAccount: "ns/sa"}}, Authorize: func(_ context.Context, req Request) (Session, error) {
		got <- req
		return Session{Path: in}, nil
	}})
	cfg := r.cfg()
	cfg.Volume = "pvc-abc"
	c, _, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	req := <-got
	if req.Volume != "pvc-abc" || req.Node != "n1" || req.ServiceAccount != "ns/sa" {
		t.Fatalf("the policy got %+v", req)
	}
	cfg.Volume = "has space"
	if _, _, err := Dial(context.Background(), cfg); err == nil {
		t.Fatal("a volume name with a space was sent")
	}
}
