package volume_test

// These tests need a real XFS directory with project quota enforced and
// root (or CAP_SYS_ADMIN, CAP_FOWNER, CAP_CHOWN, CAP_MKNOD). Set
// XFSP_TEST_BASE to such a directory. They are never skipped by themselves:
// without the variable they fail, and only XFSP_FS_TESTS=off turns them into
// a printed notice, so a run that did not test the file system says so.

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zystem/xfsprovisioner/internal/mountinfo"
	"github.com/zystem/xfsprovisioner/internal/preflight"
	"github.com/zystem/xfsprovisioner/internal/volume"
	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

const mib = 1 << 20

type env struct {
	base string
	dev  string
	st   *volume.Store
}

func setup(t *testing.T) *env {
	t.Helper()
	root := os.Getenv("XFSP_TEST_BASE")
	if root == "" {
		if os.Getenv("XFSP_FS_TESTS") == "off" {
			t.Skip("NOT RUN: XFSP_FS_TESTS=off; the file system tests run on the Talos test volume (tools/cluster_fs_test.py)")
		}
		t.Fatal("XFSP_TEST_BASE is not set: the file system tests did not run. Point it to an XFS directory with prjquota, or set XFSP_FS_TESTS=off to say so explicitly")
	}
	base, err := os.MkdirTemp(root, "xfsp-test-")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := mountinfo.Self()
	if err != nil {
		t.Fatal(err)
	}
	m, err := mountinfo.Find(ms, base)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := mountinfo.BlockDevice(m, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := volume.Open(base, dev)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		infos, _ := st.Scan()
		for _, i := range infos {
			if i.Project >= volume.ProjectMin {
				_ = xfsquota.SetLimit(dev, i.Project, 0)
			}
		}
		_ = st.Close()
		_ = os.RemoveAll(base) //nolint:gosec // G703: base is the test's own temporary directory
	})
	return &env{base: base, dev: dev, st: st}
}

func spec(name, uid string, size uint64) volume.Spec {
	return volume.Spec{Name: name, PVUID: uid, Size: size, Mode: 0o770, UID: 0, GID: 0}
}

// write writes n bytes in 64 KiB pieces and returns how many were written
// and the error that stopped it.
func write(path string, n int) (int, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: the test reads a file that it made in its own temporary directory
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 64<<10)
	total := 0
	for total < n {
		w, err := f.Write(buf[:min(len(buf), n-total)])
		total += w
		if err != nil {
			return total, err
		}
	}
	return total, f.Sync()
}

func TestEnsureCreatesAndIsIdempotent(t *testing.T) {
	e := setup(t)
	r, err := e.st.Ensure(spec("ns_a_11111111", "uid-a", 10*mib))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Created || !r.ProjectChanged || !r.LimitChanged || r.Project < volume.ProjectMin {
		t.Errorf("first call: %+v", r)
	}
	r2, err := e.st.Ensure(spec("ns_a_11111111", "uid-a", 10*mib))
	if err != nil {
		t.Fatal(err)
	}
	if r2.Created || r2.ProjectChanged || r2.LimitChanged || r2.Project != r.Project {
		t.Errorf("second call changed something: %+v", r2)
	}
	pid, inh, err := xfsquota.Project(filepath.Join(e.base, "ns_a_11111111"))
	if err != nil || pid != r.Project || !inh {
		t.Errorf("project %d inherit %v err %v", pid, inh, err)
	}
	st, err := os.Stat(filepath.Join(e.base, "ns_a_11111111"))
	if err != nil || st.Mode().Perm() != 0o770 {
		t.Errorf("mode %v err %v", st.Mode(), err)
	}
}

func TestLimitStopsWritesWithENOSPC(t *testing.T) {
	e := setup(t)
	if _, err := e.st.Ensure(spec("ns_b_22222222", "uid-b", 10*mib)); err != nil {
		t.Fatal(err)
	}
	n, err := write(filepath.Join(e.base, "ns_b_22222222", "f"), 20*mib)
	if !xfsquota.IsNoSpace(err) {
		t.Fatalf("wrote %d bytes, error %v, want ENOSPC", n, err)
	}
	if n < 9*mib || n > 10*mib {
		t.Errorf("stopped after %d bytes, want about 10 MiB", n)
	}
	u, err := e.st.Usage("ns_b_22222222")
	if err != nil {
		t.Fatal(err)
	}
	if u.HardBytes != 10*mib || u.UsedBytes > 10*mib || u.UsedBytes < 9*mib {
		t.Errorf("usage %+v", u)
	}
}

func TestRaiseAndLowerLimit(t *testing.T) {
	e := setup(t)
	name := "ns_c_33333333"
	if _, err := e.st.Ensure(spec(name, "uid-c", 4*mib)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.base, name, "f")
	if _, err := write(p, 8*mib); !xfsquota.IsNoSpace(err) {
		t.Fatalf("want ENOSPC, got %v", err)
	}
	// Raise with the file in use: no remount, takes effect at once.
	if err := e.st.SetSize(name, 20*mib); err != nil {
		t.Fatal(err)
	}
	if _, err := write(p, 8*mib); err != nil {
		t.Fatalf("write after raising: %v", err)
	}
	// Lower below the usage: accepted, files stay readable, new writes fail.
	if err := e.st.SetSize(name, 2*mib); err != nil {
		t.Fatal(err)
	}
	if _, err := write(p, 1*mib); !xfsquota.IsNoSpace(err) {
		t.Errorf("write over a lowered limit: %v, want ENOSPC", err)
	}
	f, err := os.Open(p) //nolint:gosec // G304: the test reads a file that it made in its own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if n, err := io.Copy(io.Discard, f); err != nil || n < 8*mib {
		t.Errorf("read %d bytes, %v", n, err)
	}
}

func TestSubdirectoryInheritsProject(t *testing.T) {
	e := setup(t)
	name := "ns_d_44444444"
	r, err := e.st.Ensure(spec(name, "uid-d", 10*mib))
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(e.base, name, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	pid, inh, err := xfsquota.Project(sub)
	if err != nil || pid != r.Project || !inh {
		t.Errorf("sub-directory project %d inherit %v err %v, want %d", pid, inh, err, r.Project)
	}
	if _, err := write(filepath.Join(sub, "f"), 20*mib); !xfsquota.IsNoSpace(err) {
		t.Errorf("a file in a sub-directory is not limited: %v", err)
	}
}

func TestVolumesDoNotAffectEachOther(t *testing.T) {
	e := setup(t)
	a, err := e.st.Ensure(spec("ns_e_55555555", "uid-e", 4*mib))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.st.Ensure(spec("ns_f_66666666", "uid-f", 4*mib))
	if err != nil {
		t.Fatal(err)
	}
	if a.Project == b.Project {
		t.Fatalf("both got project %d", a.Project)
	}
	if _, err := write(filepath.Join(e.base, "ns_e_55555555", "f"), 8*mib); !xfsquota.IsNoSpace(err) {
		t.Fatal("A is not full")
	}
	if _, err := write(filepath.Join(e.base, "ns_f_66666666", "f"), 3*mib); err != nil {
		t.Errorf("B failed because A is full: %v", err)
	}
}

func TestScanRebuildsTableAndMarker(t *testing.T) {
	e := setup(t)
	var want []uint32
	for i, n := range []string{"ns_g_aaaaaaaa", "ns_h_bbbbbbbb", "ns_i_cccccccc"} {
		r, err := e.st.Ensure(spec(n, "uid-"+n, uint64(i+1)*mib))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, r.Project)
	}
	// A new store, as after an agent restart: it must see the same table.
	st2, err := volume.Open(e.base, e.dev)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	infos, err := st2.Scan()
	if err != nil || len(infos) != 3 {
		t.Fatalf("scan: %v %v", infos, err)
	}
	for i, in := range infos {
		if in.Project != want[i] || in.PVUID != "uid-"+in.Name || !in.Inherit {
			t.Errorf("%d: %+v want project %d", i, in, want[i])
		}
	}
	if d := volume.Duplicates(infos); len(d) != 0 {
		t.Errorf("duplicates: %v", d)
	}
	next, err := volume.NextProject(infos)
	if err != nil || next != volume.ProjectMin+3 {
		t.Errorf("next project %d, %v", next, err)
	}
	// Restart changes nothing.
	for i, n := range []string{"ns_g_aaaaaaaa", "ns_h_bbbbbbbb", "ns_i_cccccccc"} {
		r, err := st2.Ensure(spec(n, "uid-"+n, uint64(i+1)*mib))
		if err != nil || r.Created || r.ProjectChanged || r.LimitChanged {
			t.Errorf("%s after restart: %+v %v", n, r, err)
		}
	}
}

func TestForeignMarkerIsRefused(t *testing.T) {
	e := setup(t)
	if _, err := e.st.Ensure(spec("ns_j_dddddddd", "uid-one", mib)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Ensure(spec("ns_j_dddddddd", "uid-two", mib)); err == nil {
		t.Error("a directory of another PV was taken over")
	}
	// A directory that was not made by the agent has no marker and is not taken.
	if err := os.Mkdir(filepath.Join(e.base, "plain"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Ensure(spec("plain", "uid-x", mib)); err == nil {
		t.Error("a directory without a marker was taken over")
	}
}

func TestNamesCannotLeaveTheBase(t *testing.T) {
	e := setup(t)
	for _, n := range []string{"../x", "a/b", "", ".", "..", "/etc"} {
		if _, err := e.st.Ensure(spec(n, "u", mib)); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	// A symlink inside the base that points out is not followed.
	out := t.TempDir()
	if err := os.Symlink(out, filepath.Join(e.base, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Ensure(spec("link", "u", mib)); err == nil {
		t.Error("a symlink was followed out of the base")
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("something was written outside the base: %v", ents)
	}
}

func TestStatfsShowsTheQuota(t *testing.T) {
	e := setup(t)
	name := "ns_k_eeeeeeee"
	if _, err := e.st.Ensure(spec(name, "uid-k", 30*mib)); err != nil {
		t.Fatal(err)
	}
	var sf unix.Statfs_t
	if err := unix.Statfs(filepath.Join(e.base, name), &sf); err != nil {
		t.Fatal(err)
	}
	if got := sf.Blocks * uint64(sf.Bsize); got != 30*mib { //nolint:gosec // G115: the block size of a test file system is positive
		t.Errorf("statfs size %d, want %d", got, 30*mib)
	}
}

func TestPreflightOnRealVolume(t *testing.T) {
	e := setup(t)
	ms, _ := mountinfo.Self()
	m, _ := mountinfo.Find(ms, e.base)
	r := preflight.Check(preflight.Config{
		Base: e.base, ExpectedMountpoint: m.MountPoint, MinFreePercent: 1, DevDir: t.TempDir(),
	})
	if r.Reason != preflight.OK {
		t.Fatalf("%s: %v", r.Reason, r.Err)
	}
	if r.Dev == "" || r.Size == 0 {
		t.Errorf("%+v", r)
	}
	// The probe cleaned up after itself.
	ents, _ := os.ReadDir(e.base)
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), ".xfsprovisioner-probe") {
			t.Errorf("probe left %s", en.Name())
		}
	}
	// A wrong expected mount point is a stale mount.
	r = preflight.Check(preflight.Config{Base: e.base, ExpectedMountpoint: "/", DevDir: t.TempDir()})
	if m.MountPoint != "/" && r.Reason != preflight.StaleMount {
		t.Errorf("expected stale_mount, got %s", r.Reason)
	}
	// An impossible free-space demand is reported as low_space.
	r = preflight.Check(preflight.Config{Base: e.base, MinFreePercent: 101, DevDir: t.TempDir()})
	if r.Reason != preflight.LowSpace {
		t.Errorf("expected low_space, got %s", r.Reason)
	}
}

// A full volume must still be reconciled: raising its limit has to work even
// when no byte, not even an extended attribute, can be written.
func TestFullVolumeCanStillBeReconciledAndRaised(t *testing.T) {
	e := setup(t)
	name := "ns_l_ffffffff"
	if _, err := e.st.Ensure(spec(name, "uid-l", 4*mib)); err != nil {
		t.Fatal(err)
	}
	if _, err := write(filepath.Join(e.base, name, "f"), 8*mib); !xfsquota.IsNoSpace(err) {
		t.Fatalf("not full: %v", err)
	}
	r, err := e.st.Ensure(spec(name, "uid-l", 4*mib))
	if err != nil || r.Created || r.ProjectChanged || r.LimitChanged {
		t.Fatalf("same size on a full volume: %+v %v", r, err)
	}
	r, err = e.st.Ensure(spec(name, "uid-l", 16*mib))
	if err != nil || !r.LimitChanged {
		t.Fatalf("raise on a full volume: %+v %v", r, err)
	}
	if _, err := write(filepath.Join(e.base, name, "g"), 4*mib); err != nil {
		t.Errorf("write after raising: %v", err)
	}
}

func TestRemoveDeletesFilesAndLiftsTheLimit(t *testing.T) {
	e := setup(t)
	res, err := e.st.Ensure(spec("gone", "uid-gone", 4*mib))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.base, "gone")
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := write(filepath.Join(dir, "a", "b", "f"), mib); err != nil {
		t.Fatal(err)
	}
	// A link that points outside the base: the target must survive.
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Remove("gone", "uid-gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("directory is still there: %v", err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" { //nolint:gosec // G304: the test reads a file that it made in its own temporary directory
		t.Errorf("the target of a link was touched: %q %v", b, err)
	}
	u, err := xfsquota.GetUsage(e.dev, res.Project)
	if err != nil {
		t.Fatal(err)
	}
	if u.HardBytes != 0 {
		t.Errorf("limit %d, want 0 (no limit)", u.HardBytes)
	}
	// A second call is a no-op.
	if err := e.st.Remove("gone", "uid-gone"); err != nil {
		t.Errorf("second Remove: %v", err)
	}
}

func TestRemoveRefusesWrongOwnerAndNoMarker(t *testing.T) {
	e := setup(t)
	if _, err := e.st.Ensure(spec("mine", "uid-mine", mib)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Remove("mine", "uid-other"); err == nil {
		t.Error("removed a directory of another PV")
	}
	if err := e.st.Remove("mine", ""); err == nil {
		t.Error("removed with an empty owner")
	}
	if _, err := os.Stat(filepath.Join(e.base, "mine")); err != nil {
		t.Errorf("directory lost: %v", err)
	}
	// A directory that was never ours has no marker, so no PV UID matches.
	if err := os.Mkdir(filepath.Join(e.base, "foreign"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Remove("foreign", "uid-mine"); err == nil {
		t.Error("removed a directory without a marker")
	}
	for _, bad := range []string{"..", ".", "a/b", ""} {
		if err := e.st.Remove(bad, "x"); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
}

func TestPruneOlderRemovesOnlyOldFiles(t *testing.T) {
	e := setup(t)
	if _, err := e.st.Ensure(spec("logs", "uid-logs", 4*mib)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.base, "logs")
	old := time.Now().Add(-48 * time.Hour)
	mk := func(rel string, mt time.Time) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	mk("old.log", old)
	mk("sub/old2.log", old)
	mk("sub/new.log", time.Now())
	mk("deep/er/old3.log", old)
	// Old directories are made old after their files, because writing a file
	// changes the mtime of its directory.
	for _, d := range []string{"deep/er", "deep"} {
		if err := os.Chtimes(filepath.Join(dir, d), old, old); err != nil {
			t.Fatal(err)
		}
	}
	// A link to a file outside, with an old mtime of its own, is removed as a
	// link; the target stays.
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "lnk")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lutimes(filepath.Join(dir, "lnk"), []unix.Timeval{{Sec: old.Unix()}, {Sec: old.Unix()}}); err != nil {
		t.Fatal(err)
	}
	n, err := e.st.PruneOlder("logs", time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("removed %d files, want 4 (old.log, sub/old2.log, deep/er/old3.log, lnk)", n)
	}
	for _, gone := range []string{"old.log", "sub/old2.log", "deep", "lnk"} {
		if _, err := os.Lstat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "new.log")); err != nil {
		t.Errorf("a new file was removed: %v", err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" { //nolint:gosec // G304: the test reads a file that it made in its own temporary directory
		t.Errorf("the target of a link was touched: %q %v", b, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the volume directory itself must stay: %v", err)
	}
}

// The incoming directory of a move has its own marker and limit; when the new PV exists the
// directory is adopted: the marker changes, the data and the limit stay.
func TestIncomingDirectoryIsAdoptedByTheNewPV(t *testing.T) {
	e := setup(t)
	name := "ns_mv_aaaaaaaa"
	inc := volume.IncomingMarker("uid-old")
	if _, err := e.st.Ensure(spec(name, inc, 4*mib)); err != nil {
		t.Fatal(err)
	}
	if _, err := write(filepath.Join(e.base, name, "data"), 1*mib); err != nil {
		t.Fatal(err)
	}
	// Another PV may not take it without saying where it comes from.
	if _, err := e.st.Ensure(spec(name, "uid-new", 4*mib)); err == nil {
		t.Fatal("a PV took an incoming directory without AdoptFrom")
	}
	sp := spec(name, "uid-new", 4*mib)
	sp.AdoptFrom = inc
	r, err := e.st.Ensure(sp)
	if err != nil || r.Created || r.LimitChanged {
		t.Fatalf("adopt: %+v %v", r, err)
	}
	infos, err := e.st.Scan()
	if err != nil {
		t.Fatal(err)
	}
	var got *volume.Info
	for i := range infos {
		if infos[i].Name == name {
			got = &infos[i]
		}
	}
	if got == nil || got.PVUID != "uid-new" {
		t.Fatalf("marker after adopt: %+v", got)
	}
	if st, err := os.Stat(filepath.Join(e.base, name, "data")); err != nil || st.Size() != 1*mib {
		t.Fatalf("the data did not stay: %v", err)
	}
	// A directory of yet another PV is never adopted, whatever AdoptFrom says.
	other := spec("ns_other_bbbbbbbb", "uid-other", 4*mib)
	if _, err := e.st.Ensure(other); err != nil {
		t.Fatal(err)
	}
	other.PVUID, other.AdoptFrom = "uid-x", inc
	if _, err := e.st.Ensure(other); err == nil {
		t.Fatal("a directory of another PV was adopted")
	}
}

func TestRenameKeepsTheMarkerAndTheLimit(t *testing.T) {
	e := setup(t)
	name := "ns_rn_cccccccc"
	if _, err := e.st.Ensure(spec(name, "uid-rn", 4*mib)); err != nil {
		t.Fatal(err)
	}
	if _, err := write(filepath.Join(e.base, name, "data"), 1*mib); err != nil {
		t.Fatal(err)
	}
	before, _ := e.st.Scan()
	if err := e.st.Rename(name, name+volume.MovedSuffix); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.base, name)); err == nil {
		t.Fatal("the old name is still there")
	}
	after, _ := e.st.Scan()
	var b, a *volume.Info
	for i := range before {
		if before[i].Name == name {
			b = &before[i]
		}
	}
	for i := range after {
		if after[i].Name == name+volume.MovedSuffix {
			a = &after[i]
		}
	}
	if b == nil || a == nil || a.PVUID != "uid-rn" || a.Project != b.Project || !a.Inherit {
		t.Fatalf("before %+v after %+v", b, a)
	}
	// The limit still counts the files of the renamed directory.
	if u, err := e.st.UsageByProject(a.Project); err != nil || u.HardBytes != 4*mib || u.UsedBytes < 1*mib {
		t.Fatalf("usage %+v %v", u, err)
	}
	// It does not replace a directory, not even an empty one, and does not leave the base.
	if _, err := e.st.Ensure(spec(name, "uid-other", 4*mib)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Rename(name, name+volume.MovedSuffix); err == nil {
		t.Fatal("renamed over an existing directory")
	}
	for _, bad := range []string{"../x", "a/b", "", ".."} {
		if e.st.Rename(name+volume.MovedSuffix, bad) == nil || e.st.Rename(bad, "y") == nil {
			t.Errorf("name %q was accepted", bad)
		}
	}
}

func TestIncomingMarker(t *testing.T) {
	m := volume.IncomingMarker("abc")
	if uid, ok := volume.IncomingUID(m); !ok || uid != "abc" {
		t.Fatalf("%q %v", uid, ok)
	}
	for _, bad := range []string{"", "abc", "incoming:", "Incoming:abc"} {
		if _, ok := volume.IncomingUID(bad); ok {
			t.Errorf("%q is not an incoming marker", bad)
		}
	}
}
