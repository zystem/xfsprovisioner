// Package door is the TLS door to the rsync daemon of a move (SPEC 6.9).
//
// On the target node the agent runs a Server: a TLS 1.3 listener that, for each
// connection, reads a bearer token, asks the API server who sent it, asks the
// caller's policy what the sender may write, and then runs "rsync --server
// --daemon" on the connection with one module whose path is the incoming
// directory and "use chroot = yes". Nothing else listens.
//
// On the source node the agent runs "rsync --rsh=<agent> rsh": Rsh dials the
// door with the pinned fingerprint, sends the token and bridges the standard
// input and output of rsync to the connection.
package door

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Identity is who a token belongs to, as the API server says.
type Identity struct {
	Node           string // authentication.kubernetes.io/node-name
	ServiceAccount string // "namespace/name"
	Pod            string
}

// Reviewer asks the API server who owns a token. It returns an error for a token
// that is not valid, has the wrong audience, or carries no node name.
type Reviewer interface {
	Review(ctx context.Context, token string) (Identity, error)
}

// Request is what a sender asked for: who it is (from the token) and which volume it
// wants to write, the name of the PV, which the sender names on the first line.
type Request struct {
	Identity
	Volume string
}

// Session is what an Authorize function allows: the directory the sender may
// write into. The path must be absolute and clean; it is the root of the
// module, so rsync cannot write above it.
type Session struct {
	Path string
}

// Authorize decides whether the sender may open a session. Its error is only
// logged: the sender gets the one word REFUSED.
type Authorize func(ctx context.Context, req Request) (Session, error)

// Server is the door of the target node.
type Server struct {
	Reviewer  Reviewer
	Authorize Authorize
	// RsyncPath is the rsync binary (the one built static into the image).
	RsyncPath string
	// TempDir holds the module configuration of the running sessions (mode 0700).
	TempDir string
	// Handshake bounds the time from accept to the answer (default 10 s).
	Handshake time.Duration
	// MaxSession bounds one session (default 24 h): a move that takes longer is stuck.
	MaxSession time.Duration
	// Grace is how long rsync gets to exit after the connection ended (default 5 s).
	Grace time.Duration
	Log   *slog.Logger

	mu     sync.Mutex
	active map[string]bool // incoming paths in use: one session for each
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Serve accepts connections on ln until ctx ends. It returns when ln is closed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); _ = ln.Close() }()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.handle(ctx, c) }()
	}
}

const maxTokenLine = 16 << 10

func (s *Server) handle(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	log := s.log().With("remote", c.RemoteAddr().String())
	_ = c.SetDeadline(time.Now().Add(orDefault(s.Handshake, 10*time.Second)))
	br := bufio.NewReaderSize(c, maxTokenLine+1)
	line, err := br.ReadSlice('\n')
	if err != nil {
		log.Warn("door: no token line", "error", err)
		return
	}
	// The first line is "<token> <volume>": a token has no space; the volume is the name of a PV.
	token, volume, _ := strings.Cut(strings.TrimSpace(string(line)), " ")
	id, err := s.Reviewer.Review(ctx, token)
	if err != nil {
		log.Warn("door: token refused", "error", err)
		refuse(c)
		return
	}
	sess, err := s.Authorize(ctx, Request{Identity: id, Volume: strings.TrimSpace(volume)})
	if err != nil {
		log.Warn("door: sender not allowed", "volume", volume, "node", id.Node, "serviceAccount", id.ServiceAccount, "pod", id.Pod, "error", err)
		refuse(c)
		return
	}
	if err := checkPath(sess.Path); err != nil {
		log.Error("door: bad incoming path", "path", sess.Path, "error", err)
		refuse(c)
		return
	}
	if !s.claim(sess.Path) {
		log.Warn("door: a session is running on this directory", "path", sess.Path, "node", id.Node)
		_, _ = c.Write([]byte("BUSY\n"))
		return
	}
	defer s.release(sess.Path)
	conf, err := s.writeConfig(sess.Path)
	if err != nil {
		log.Error("door: module configuration", "error", err)
		refuse(c)
		return
	}
	defer func() { _ = os.Remove(conf) }()
	log.Info("door: session", "node", id.Node, "pod", id.Pod, "path", sess.Path)
	if _, err := c.Write([]byte("OK\n")); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	s.run(ctx, log, c, br, conf)
}

func refuse(c net.Conn) { _, _ = c.Write([]byte("REFUSED\n")) }

func (s *Server) claim(p string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = map[string]bool{}
	}
	if s.active[p] {
		return false
	}
	s.active[p] = true
	return true
}

func (s *Server) release(p string) {
	s.mu.Lock()
	delete(s.active, p)
	s.mu.Unlock()
}

// run starts rsync with the connection as its standard input and output. It does
// not use exec.Cmd.Stdin with a reader that is not a file: Wait would then wait
// for the copy, which ends only when the sender hangs up (it hung in the spike).
func (s *Server) run(ctx context.Context, log *slog.Logger, c net.Conn, br *bufio.Reader, conf string) {
	rctx, cancel := context.WithTimeout(ctx, orDefault(s.MaxSession, 24*time.Hour))
	defer cancel()
	cmd := exec.CommandContext(rctx, s.RsyncPath, "--server", "--daemon", "--config="+conf, ".") //nolint:gosec // G204: the path of rsync is the agent's own flag, the arguments are fixed
	cmd.Stdout = c
	cmd.Stderr = logWriter{log}
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Error("door: rsync stdin", "error", err)
		return
	}
	cmd.Cancel = func() error { return cmd.Process.Kill() }
	cmd.WaitDelay = orDefault(s.Grace, 5*time.Second)
	if err := cmd.Start(); err != nil {
		log.Error("door: start rsync", "error", err)
		return
	}
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(in, br) // ends when the sender hangs up
		_ = in.Close()
		close(gone)
	}()
	go func() {
		<-gone
		// The sender is gone: rsync sees the end of its input and exits; if it
		// does not, kill it, or it would hold the module for ever (the spike saw 1-2 s).
		select {
		case <-time.After(orDefault(s.Grace, 5*time.Second)):
			cancel()
		case <-rctx.Done():
		}
	}()
	if err := cmd.Wait(); err != nil && rctx.Err() == nil {
		log.Warn("door: rsync ended", "error", err)
	}
}

type logWriter struct{ l *slog.Logger }

func (w logWriter) Write(p []byte) (int, error) {
	if t := strings.TrimSpace(string(p)); t != "" {
		w.l.Info("rsync", "message", t)
	}
	return len(p), nil
}

// checkPath refuses what could break the configuration file or leave the
// directory it is meant for.
func checkPath(p string) error {
	switch {
	case p == "" || !filepath.IsAbs(p):
		return errors.New("the path is not absolute")
	case filepath.Clean(p) != p || p == "/":
		return errors.New("the path is not clean, or is the root")
	case strings.ContainsAny(p, "\x00\r\n\t[]#;"):
		return errors.New("the path has a character that the module configuration cannot hold")
	}
	return nil
}

// ModuleConfig is the configuration of one session: one write-only module at
// path, chrooted, numeric ids, no listing. checkPath must have passed.
func ModuleConfig(path string) string {
	return "use chroot = yes\n" +
		"numeric ids = yes\n" +
		"list = no\n" +
		"read only = no\n" +
		"write only = yes\n" +
		"uid = 0\n" +
		"gid = 0\n" +
		"timeout = 300\n" +
		"[move]\n" +
		"  path = " + path + "\n" +
		// With -X the sender would copy the marker of its own directory over the marker of the incoming
		// one (found in the cluster test), and a sender may not rewrite our markers at all.
		"  filter = -x user.xfsprovisioner.*\n"
}

func (s *Server) writeConfig(path string) (string, error) {
	f, err := os.CreateTemp(s.TempDir, "rsyncd-*.conf")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(ModuleConfig(path))
	if cerr := f.Close(); err == nil {
		err = cerr // the file was written: a failed close can lose data
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// NewCertificate makes a self-signed certificate valid for the given time and
// the SHA-256 fingerprint (hex) of it, which the clients pin.
func NewCertificate(now time.Time, valid time.Duration) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "xfsprovisioner-door"},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(valid),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, hex.EncodeToString(sum[:]), nil
}

// Listen starts the TLS listener (TLS 1.3 only).
func Listen(addr string, cert tls.Certificate) (net.Listener, error) {
	return tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})
}

// DialConfig says where the door is and how to prove who we are.
type DialConfig struct {
	Addr      string // host:port
	PinSHA256 string // hex fingerprint of the certificate of the door
	TokenFile string // a projected ServiceAccount token with the audience of the door
	Volume    string // the name of the PV that the sender wants to write; no space
	Timeout   time.Duration
}

// Dial connects, sends the token and waits for OK. The connection is returned
// with whatever the door sent after OK still buffered, so use the returned reader.
func Dial(ctx context.Context, cfg DialConfig) (net.Conn, *bufio.Reader, error) {
	tok, err := os.ReadFile(cfg.TokenFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read the token: %w", err)
	}
	pin := strings.ToLower(cfg.PinSHA256)
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: orDefault(cfg.Timeout, 10*time.Second)}, Config: &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The certificate is self-signed: the pin replaces the chain.
		InsecureSkipVerify: true, //nolint:gosec // G402: the chain is not checked on purpose; VerifyConnection below checks the pin of the one certificate, and it runs on resumed sessions too
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the door sent no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(sum[:]) != pin {
				return errors.New("the certificate of the door is not the pinned one")
			}
			return nil
		},
	}}
	conn, err := d.DialContext(ctx, "tcp", cfg.Addr)
	if err != nil {
		return nil, nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(orDefault(cfg.Timeout, 10*time.Second)))
	if strings.ContainsAny(cfg.Volume, " \r\n\t") {
		_ = conn.Close()
		return nil, nil, errors.New("the volume name has a space or a line break")
	}
	if _, err := fmt.Fprintf(conn, "%s %s\n", strings.TrimSpace(string(tok)), cfg.Volume); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("the door gave no answer: %w", err)
	}
	if a := strings.TrimSpace(line); a != "OK" {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("the door answered %q", a)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, br, nil
}

// Rsh is the program that rsync runs in place of a remote shell: it connects to
// the door and copies stdin to the connection and the connection to stdout.
// It returns when the door closes the connection.
func Rsh(ctx context.Context, cfg DialConfig, stdin io.Reader, stdout io.Writer) error {
	conn, br, err := Dial(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	go func() {
		_, _ = io.Copy(conn, stdin)
		if tc, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, br)
	return err
}

// Names of the environment variables that the agent sets for "rsync --rsh=<agent> rsh".
const (
	EnvAddr      = "XFSP_DOOR_ADDR"
	EnvPin       = "XFSP_DOOR_PIN"
	EnvTokenFile = "XFSP_DOOR_TOKEN_FILE" //nolint:gosec // G101: the name of an environment variable, not a credential
	EnvVolume    = "XFSP_DOOR_VOLUME"
)

// RshFromEnv is the "rsh" mode of the agent binary: rsync starts it as its remote
// shell with the host and the remote command as arguments, which it ignores; the
// door is named by the environment.
func RshFromEnv(ctx context.Context, getenv func(string) string, stdin io.Reader, stdout io.Writer) error {
	cfg := DialConfig{Addr: getenv(EnvAddr), PinSHA256: getenv(EnvPin), TokenFile: getenv(EnvTokenFile), Volume: getenv(EnvVolume)}
	for name, v := range map[string]string{EnvAddr: cfg.Addr, EnvPin: cfg.PinSHA256, EnvTokenFile: cfg.TokenFile, EnvVolume: cfg.Volume} {
		if v == "" {
			return fmt.Errorf("%s is not set", name)
		}
	}
	return Rsh(ctx, cfg, stdin, stdout)
}
