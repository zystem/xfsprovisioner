package preflight

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// Two probes that run together spoil each other (one project ID, one limit): the lock lets one run at a time.
func TestProbeLockRunsOneProbeAtATime(t *testing.T) {
	dir := t.TempDir()
	var running, most, runs atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := withProbeLock(dir, 10*time.Second, func() error {
				n := running.Add(1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				runs.Add(1)
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if runs.Load() != 8 || most.Load() != 1 {
		t.Fatalf("runs %d (want 8), most at once %d (want 1)", runs.Load(), most.Load())
	}
}

// A probe that cannot get the lock in time fails with the reason; it does not run beside the other probe.
func TestProbeLockGivesUpAfterTheWait(t *testing.T) {
	dir := t.TempDir()
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- withProbeLock(dir, 10*time.Second, func() error { close(inside); <-release; return nil })
	}()
	<-inside
	ran := false
	err := withProbeLock(dir, 200*time.Millisecond, func() error { ran = true; return nil })
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if err == nil || !strings.Contains(err.Error(), "probe lock: another probe held") || ran {
		t.Fatalf("err %v, ran %v", err, ran)
	}
	// After the holder ends the lock is free again.
	if err := withProbeLock(dir, time.Second, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestProbeLockFileNameIsNotAProbeDirectory(t *testing.T) {
	if strings.HasPrefix(probeLockName, probePrefix) {
		t.Fatalf("%s would be removed as a probe leftover", probeLockName)
	}
}
