package preflight

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zystem/xfsprovisioner/internal/mountinfo"
)

func opts(s string) mountinfo.Mount {
	m := mountinfo.Mount{Options: map[string]string{}}
	for _, o := range strings.Split(s, ",") {
		m.Options[o] = ""
	}
	return m
}

func TestEnforcesProjectQuota(t *testing.T) {
	cases := map[string]bool{
		"rw,prjquota":             true,
		"rw,pquota":               true,
		"rw,prjquota,pqnoenforce": false,
		"rw,noquota":              false,
		"rw":                      false,
		"rw,usrquota":             false,
	}
	for o, want := range cases {
		if got := enforcesProjectQuota(opts(o)); got != want {
			t.Errorf("%q: got %v want %v", o, got, want)
		}
	}
}

func TestNoBase(t *testing.T) {
	r := Check(Config{Base: "/definitely/not/here"})
	if r.Reason != NoBase {
		t.Errorf("got %s", r.Reason)
	}
}

// /dev/shm is tmpfs everywhere: the check must say so and must not go on to
// the quota steps.
func TestNotXFSDevShm(t *testing.T) {
	if _, err := os.Stat("/dev/shm"); err != nil {
		t.Fatal(err)
	}
	if r := Check(Config{Base: "/dev/shm"}); r.Reason != NotXFS {
		t.Errorf("got %s (%v)", r.Reason, r.Err)
	}
}

func TestAllReasonsUnique(t *testing.T) {
	seen := map[Reason]bool{}
	for _, r := range All {
		if seen[r] {
			t.Errorf("duplicate %s", r)
		}
		seen[r] = true
	}
}

// A probe that was killed leaves a directory named with its process number; the next probe has another number.
func TestRemoveProbeLeftoversRemovesEveryProbeDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{".xfsprovisioner-probe-1", ".xfsprovisioner-probe-26890", "volume-a"} {
		if err := os.MkdirAll(filepath.Join(dir, n, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n, "data"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	removeProbeLeftovers(r)
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "volume-a" {
		t.Fatalf("left: %v", left)
	}
}
