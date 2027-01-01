// Package preflight decides whether a node can give out volumes with quotas.
package preflight

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zystem/xfsprovisioner/internal/mountinfo"
	"github.com/zystem/xfsprovisioner/internal/volume"
	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

// Reason says why a node is or is not ready. The strings are metric labels.
type Reason string

const (
	OK         Reason = "ok"
	NoBase     Reason = "base_missing"
	NotXFS     Reason = "not_xfs"
	StaleMount Reason = "stale_mount"
	NoQuota    Reason = "no_prjquota"
	NoDevice   Reason = "no_device"
	ProbeFail  Reason = "probe_failed"
	QuotaPerm  Reason = "quota_denied"
	LowSpace   Reason = "low_space"
)

// All lists every reason, for the metric.
var All = []Reason{OK, NoBase, NotXFS, StaleMount, NoQuota, NoDevice, ProbeFail, QuotaPerm, LowSpace}

const xfsMagic = 0x58465342

// Config is the input of Check.
type Config struct {
	Base               string
	ExpectedMountpoint string            // "" skips the stale-mount check
	MinFreePercent     float64           // 0 skips the free-space check
	DevDir             string            // where a block node is made when /dev has none
	Mounts             []mountinfo.Mount // nil: read /proc/self/mountinfo
}

// Result is the outcome of one check.
type Result struct {
	Reason Reason
	Err    error
	Dev    string // block device node, set when found
	Size   uint64 // file system size in bytes
	Free   uint64
}

func fail(r Reason, format string, a ...any) Result {
	return Result{Reason: r, Err: fmt.Errorf(format, a...)}
}

// Check runs the checks of section 6.6 in order and stops at the first failure.
func Check(c Config) Result {
	if st, err := os.Stat(c.Base); err != nil || !st.IsDir() {
		return fail(NoBase, "base path %s is not a directory: %v", c.Base, err)
	}
	mounts := c.Mounts
	if mounts == nil {
		var err error
		if mounts, err = mountinfo.Self(); err != nil {
			return fail(NoBase, "read mountinfo: %v", err)
		}
	}
	m, err := mountinfo.Find(mounts, c.Base)
	if err != nil {
		return fail(NoBase, "%v", err)
	}
	var sf unix.Statfs_t
	if err := unix.Statfs(c.Base, &sf); err != nil {
		return fail(NoBase, "statfs %s: %v", c.Base, err)
	}
	if sf.Type != xfsMagic || m.FSType != "xfs" {
		return fail(NotXFS, "%s is on %q (statfs type %#x), not xfs", c.Base, m.FSType, sf.Type)
	}
	if c.ExpectedMountpoint != "" {
		want, ok := mountinfo.ByMountPoint(mounts, c.ExpectedMountpoint)
		if !ok {
			return fail(StaleMount, "mount point %s is not mounted in this view", c.ExpectedMountpoint)
		}
		if want.Major != m.Major || want.Minor != m.Minor {
			return fail(StaleMount, "%s is on device %s, but %s is on %s: the volume was mounted after this pod started",
				c.Base, m.Dev(), c.ExpectedMountpoint, want.Dev())
		}
	}
	if !enforcesProjectQuota(m) {
		return fail(NoQuota, "%s is mounted without enforced project quota (options %v)", c.Base, optionNames(m))
	}
	dev, err := mountinfo.BlockDevice(m, c.DevDir)
	if err != nil {
		return fail(NoDevice, "%v", err)
	}
	if sf.Bsize <= 0 {
		return fail(ProbeFail, "%s reports the block size %d", c.Base, sf.Bsize)
	}
	size := sf.Blocks * uint64(sf.Bsize)
	free := sf.Bavail * uint64(sf.Bsize)
	res := Result{Reason: OK, Dev: dev, Size: size, Free: free}
	lockDir := c.Base
	if c.ExpectedMountpoint != "" {
		lockDir = c.ExpectedMountpoint // the folder that agents of other installations on this node also see
	}
	if err := probeLocked(lockDir, c.Base, dev); err != nil {
		r := ProbeFail
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EACCES) {
			r = QuotaPerm
		}
		res.Reason, res.Err = r, err
		return res
	}
	if c.MinFreePercent > 0 && size > 0 && float64(free)*100/float64(size) < c.MinFreePercent {
		res.Reason = LowSpace
		res.Err = fmt.Errorf("free space %d of %d bytes is below %.1f%%", free, size, c.MinFreePercent)
	}
	return res
}

func optionNames(m mountinfo.Mount) []string {
	var o []string
	for k := range m.Options {
		o = append(o, k)
	}
	return o
}

// enforcesProjectQuota is true when the mount has prjquota or pquota and no
// noquota or pqnoenforce.
func enforcesProjectQuota(m mountinfo.Mount) bool {
	_, no := m.Options["noquota"]
	_, noenf := m.Options["pqnoenforce"]
	if no || noenf {
		return false
	}
	_, a := m.Options["prjquota"]
	_, b := m.Options["pquota"]
	return a || b
}

const probeLimit = 1 << 20 // 1 MiB

// probeLockName is the lock file that keeps two probes on one file system from running together.
const probeLockName = ".xfsprovisioner-probe.lock"

// probeLockWait is how long a probe waits for the probe of another process. A probe takes a fraction of a second.
const probeLockWait = 30 * time.Second

// probeLocked runs probe while holding an exclusive flock on a file in lockDir.
//
// The probe uses one project ID (volume.ProbeProject) and one limit for the whole file system, so two probes that
// run together (the agents of two installations on a node, each with its own base path) spoil each other: one sees
// ENOSPC when it creates its file because the other's data counts against the limit, and the other sees its 2 MiB
// written because the first has set the limit back to 0. Either one then made the node not ready (found by the
// e2e of 0.2.4, where the test agents probed every 5 s beside the installed ones). The lock is released by the
// kernel when the process ends, so a killed agent does not block the others. The lock works for the processes that
// see the same lockDir; agents that share no folder on the file system are not covered.
func probeLocked(lockDir, base, dev string) error {
	return withProbeLock(lockDir, probeLockWait, func() error { return probe(base, dev) })
}

// withProbeLock runs fn while holding the flock of probeLockName in lockDir, waiting at most wait for it.
func withProbeLock(lockDir string, wait time.Duration, fn func() error) error {
	root, err := os.OpenRoot(lockDir)
	if err != nil {
		return fmt.Errorf("probe lock: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(probeLockName, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("probe lock: %w", err)
	}
	defer func() { _ = f.Close() }() // closing releases the lock
	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("probe lock: %w", err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("probe lock: another probe held %s for %s", f.Name(), wait)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fn()
}

// probe makes a directory with a 1 MiB limit, checks that 2 MiB are refused
// with ENOSPC, and removes it. It proves that the quota is enforced, not only
// switched on.
func probe(base, dev string) (err error) {
	r, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	name := fmt.Sprintf(".xfsprovisioner-probe-%d", os.Getpid())
	removeProbeLeftovers(r) // of a probe that a kill cut short, by whatever process number it had
	if err := r.Mkdir(name, 0o700); err != nil {
		return fmt.Errorf("probe mkdir: %w", err)
	}
	defer func() {
		if e := xfsquota.SetLimit(dev, volume.ProbeProject, 0); e != nil && err == nil {
			err = e
		}
		if e := r.RemoveAll(name); e != nil && err == nil {
			err = fmt.Errorf("probe cleanup: %w", e)
		}
	}()
	d, err := r.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := xfsquota.SetProjectOfFile(d, volume.ProbeProject); err != nil {
		return err
	}
	if err := xfsquota.SetLimit(dev, volume.ProbeProject, probeLimit); err != nil {
		return err
	}
	f, err := r.OpenFile(filepath.Join(name, "data"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("probe create file: %w", err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 64<<10)
	var werr error
	for i := 0; i < 32 && werr == nil; i++ { // 2 MiB
		_, werr = f.Write(buf)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if !xfsquota.IsNoSpace(werr) {
		return fmt.Errorf("probe: writing 2 MiB under a 1 MiB limit gave %v, wanted ENOSPC", werr)
	}
	return nil
}

const probePrefix = ".xfsprovisioner-probe-"

// removeProbeLeftovers removes the directories of earlier probes. The name of a probe has the process number, so the probe of a
// process that was killed (a restart with another number) left a directory whose 1 MiB of data counted against the probe's project
// and made every later probe fail with ENOSPC: the node stayed not ready until somebody removed it (found by tools/cluster_soak.py).
// Only one probe runs at a time, so every directory with this prefix is a leftover.
func removeProbeLeftovers(r *os.Root) {
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), probePrefix) {
			_ = r.RemoveAll(e.Name())
		}
	}
}
