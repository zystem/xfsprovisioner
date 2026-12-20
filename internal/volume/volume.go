// Package volume creates and inspects the per-volume directories under the
// base path: names, the owner marker, project IDs and limits.
package volume

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

const (
	// MarkerAttr is the extended attribute that holds the PV UID. Cleanup
	// touches only directories that carry it.
	MarkerAttr = "user.xfsprovisioner.pv"

	// ProjectMin and ProjectMax bound the project IDs of the agent:
	// [2^30, 2^31). The kubelet's own range starts at 1048577.
	ProjectMin uint32 = 1 << 30
	ProjectMax uint32 = 1<<31 - 1

	// ProbeProject is reserved for the preflight probe. It is the top of
	// the range and is never given to a volume.
	ProbeProject = ProjectMax
)

// Spec says what one volume must look like.
type Spec struct {
	Name  string // directory name, see DirName
	PVUID string // the marker; for an incoming directory of a move see IncomingMarker
	// AdoptFrom, when not empty, is a marker that the directory may have now and that
	// is replaced by PVUID: the incoming directory of a move becomes the volume of the new PV.
	AdoptFrom string
	Size      uint64 // bytes; must be > 0
	Mode      fs.FileMode
	UID       int
	GID       int
}

var nameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// DirName builds "<namespace>_<pvcname>_<first 8 chars of the PV UID>".
// The three parts are checked, so the name never contains a path separator.
func DirName(namespace, pvc, pvUID string) (string, error) {
	if !nameRE.MatchString(namespace) || strings.Contains(namespace, "_") {
		return "", fmt.Errorf("bad namespace %q", namespace)
	}
	if len(pvc) == 0 || len(pvc) > 253 || !nameRE.MatchString(pvc) {
		return "", fmt.Errorf("bad PVC name %q", pvc)
	}
	u := strings.ReplaceAll(pvUID, "-", "")
	if len(u) < 8 || !regexp.MustCompile(`^[0-9a-f]+$`).MatchString(u) {
		return "", fmt.Errorf("bad PV UID %q", pvUID)
	}
	return namespace + "_" + pvc + "_" + u[:8], nil
}

// MaxSize is the largest size that is accepted anywhere: 1 PiB, more than any one XFS file system under a node-local volume.
const MaxSize = 1 << 50

// maxExponent is the largest power of ten, up or down, that a size may be written with.
const maxExponent = 1000

// exponentOutOfRange is true when s ends in a decimal exponent ("e" or "E", an optional sign and digits only) whose
// absolute value is above maxExponent. "1E" and "1Ei" are the suffixes of an exabyte and have no digits after the letter.
func exponentOutOfRange(s string) bool {
	i := strings.LastIndexAny(s, "eE")
	if i < 0 {
		return false
	}
	sign := strings.TrimLeft(s[i+1:], "+-")
	if len(s[i+1:])-len(sign) > 1 || sign == "" || strings.Trim(sign, "0123456789") != "" {
		return false // "1E", "1Ei", or not an exponent: the library judges it
	}
	digits := strings.TrimLeft(sign, "0")
	if len(digits) > 4 {
		return true
	}
	n, _ := strconv.Atoi(digits) // at most 4 digits; "" gives 0
	return n > maxExponent
}

// ParseSize reads a Kubernetes quantity ("500Mi", "2G", "1048576") and
// returns bytes. Zero, negative and fractional-byte values are refused, and
// so is a value above max (when max > 0).
func ParseSize(s string, max uint64) (uint64, error) {
	s = strings.TrimSpace(s)
	// The library does not end for an exponent of the size of 11E5899906842824 (found by FuzzParseSize on 2026-12-16, in the weekly run on
	// GitHub), and a large negative one costs time. A size of at most 1 PiB has no use for them, so they are refused before the library is asked.
	if exponentOutOfRange(s) {
		return 0, fmt.Errorf("size %q has an exponent beyond %d", s, maxExponent)
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0, fmt.Errorf("size %q: %w", s, err)
	}
	if q.Sign() <= 0 {
		return 0, fmt.Errorf("size %q must be greater than zero", s)
	}
	v, ok := q.AsInt64()
	if !ok {
		return 0, fmt.Errorf("size %q is not a whole number of bytes, or is above %d bytes", s, uint64(MaxSize))
	}
	// The library keeps a number of 19 digits or more in another form, for which AsInt64 says no: "1E" was accepted and
	// 1000000000000000000 was refused. One limit, far below that, makes the answer the same for every way of writing a size
	// (found by FuzzParseSize).
	if v > MaxSize {
		return 0, fmt.Errorf("size %q is above %d bytes (1 PiB)", s, uint64(MaxSize))
	}
	if v < xfsquota.BlockSize {
		return 0, fmt.Errorf("size %q is below one block (%d bytes)", s, xfsquota.BlockSize)
	}
	if max > 0 && uint64(v) > max {
		return 0, fmt.Errorf("size %q is above the maximum of %d bytes", s, max)
	}
	return uint64(v), nil
}

// Store works inside one base directory on one XFS file system. All names are
// resolved through os.Root, so a name or a symlink cannot leave the base.
type Store struct {
	Base string
	Dev  string // block device node, for quotactl
	root *os.Root
}

// Open opens the base directory.
func Open(base, dev string) (*Store, error) {
	r, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	return &Store{Base: base, Dev: dev, root: r}, nil
}

// Close releases the base directory.
func (s *Store) Close() error { return s.root.Close() }

// Info is what a scan finds about one directory.
type Info struct {
	Name    string
	PVUID   string // from the marker; "" when absent
	Project uint32
	Inherit bool
}

// Scan lists the directories directly under the base. A directory without the
// marker is listed with an empty PVUID; the caller never removes it.
func (s *Store) Scan() ([]Info, error) {
	d, err := s.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	ents, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		i, err := s.inspect(e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

func (s *Store) inspect(name string) (Info, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = f.Close() }()
	pid, inh, err := xfsquota.ProjectOfFile(f)
	if err != nil {
		return Info{}, err
	}
	return Info{Name: name, PVUID: getMarker(f), Project: pid, Inherit: inh}, nil
}

func getMarker(f *os.File) string {
	buf := make([]byte, 128)
	n, err := unix.Fgetxattr(int(f.Fd()), MarkerAttr, buf)
	if err != nil {
		return ""
	}
	return string(buf[:n])
}

// Duplicates returns the project IDs used by more than one directory, with
// the directory names. Such directories are never deleted.
func Duplicates(infos []Info) map[uint32][]string {
	by := map[uint32][]string{}
	for _, i := range infos {
		if i.Project >= ProjectMin && i.Project <= ProjectMax {
			by[i.Project] = append(by[i.Project], i.Name)
		}
	}
	for k, v := range by {
		if len(v) < 2 {
			delete(by, k)
		}
	}
	return by
}

// NextProject returns the lowest project ID in the agent range that is not
// used by any directory and is not the probe ID.
func NextProject(infos []Info) (uint32, error) {
	used := map[uint32]bool{ProbeProject: true}
	for _, i := range infos {
		used[i.Project] = true
	}
	for p := ProjectMin; p < ProjectMax; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, errors.New("no free project ID")
}

// Result is what Ensure did.
type Result struct {
	Project        uint32
	Created        bool
	ProjectChanged bool
	LimitChanged   bool
}

// Ensure makes the directory, its marker, its project ID and its limit. Every
// step is skipped when it is already right, so a repeated call changes nothing.
// A directory that exists with another PV's marker is an error.
func (s *Store) Ensure(sp Spec) (Result, error) {
	infos, err := s.Scan()
	if err != nil {
		return Result{}, err
	}
	res, _, err := s.EnsureWith(infos, sp)
	return res, err
}

// EnsureWith is Ensure for a caller that already has the result of Scan. It
// returns the list updated with the volume, so many volumes cost one scan.
func (s *Store) EnsureWith(infos []Info, sp Spec) (Result, []Info, error) {
	res, err := s.ensure(infos, sp)
	if err != nil {
		return res, infos, err
	}
	out := make([]Info, 0, len(infos)+1)
	for _, i := range infos {
		if i.Name != sp.Name {
			out = append(out, i)
		}
	}
	out = append(out, Info{Name: sp.Name, PVUID: sp.PVUID, Project: res.Project, Inherit: true})
	return res, out, nil
}

func (s *Store) ensure(infos []Info, sp Spec) (Result, error) {
	var res Result
	if sp.Size == 0 {
		return res, errors.New("size must be greater than zero")
	}
	if strings.ContainsAny(sp.Name, "/\x00") || sp.Name == "" || sp.Name == "." || sp.Name == ".." {
		return res, fmt.Errorf("bad directory name %q", sp.Name)
	}
	var cur *Info
	for i := range infos {
		if infos[i].Name == sp.Name {
			cur = &infos[i]
		}
	}
	if cur == nil {
		if err := s.root.Mkdir(sp.Name, 0o700); err != nil {
			return res, err
		}
		res.Created = true
	}
	f, err := s.root.Open(sp.Name)
	if err != nil {
		return res, err
	}
	defer func() { _ = f.Close() }()

	if !res.Created {
		if m := getMarker(f); m != sp.PVUID && (sp.AdoptFrom == "" || m != sp.AdoptFrom) {
			return res, fmt.Errorf("directory %s belongs to PV %q, not %q", sp.Name, m, sp.PVUID)
		}
	}
	// Each step is done only when it is needed. A full volume (writes give
	// ENOSPC, and an extended attribute needs space too) must still be
	// reconciled, for example to raise its limit.
	fd := int(f.Fd())
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return res, err
	}
	if int(st.Uid) != sp.UID || int(st.Gid) != sp.GID {
		if err := unix.Fchown(fd, sp.UID, sp.GID); err != nil {
			return res, fmt.Errorf("chown %s: %w", sp.Name, err)
		}
	}
	if st.Mode&0o7777 != uint32(sp.Mode.Perm()) {
		if err := unix.Fchmod(fd, uint32(sp.Mode.Perm())); err != nil {
			return res, fmt.Errorf("chmod %s: %w", sp.Name, err)
		}
	}
	if getMarker(f) != sp.PVUID {
		if err := unix.Fsetxattr(fd, MarkerAttr, []byte(sp.PVUID), 0); err != nil {
			return res, fmt.Errorf("set marker on %s: %w", sp.Name, err)
		}
	}

	pid, inh, err := xfsquota.ProjectOfFile(f)
	if err != nil {
		return res, err
	}
	if pid < ProjectMin || pid > ProjectMax || pid == ProbeProject {
		// No project of ours yet: take the lowest free one.
		pid, err = NextProject(infos)
		if err != nil {
			return res, err
		}
		inh = false
	}
	if !inh || res.Created {
		if err := xfsquota.SetProjectOfFile(f, pid); err != nil {
			return res, err
		}
		res.ProjectChanged = true
	}
	res.Project = pid

	u, err := xfsquota.GetUsage(s.Dev, pid)
	if err != nil {
		return res, err
	}
	if u.HardBytes != sp.Size/xfsquota.BlockSize*xfsquota.BlockSize || u.SoftBytes != u.HardBytes {
		if err := xfsquota.SetLimit(s.Dev, pid, sp.Size); err != nil {
			return res, err
		}
		res.LimitChanged = true
	}
	return res, nil
}

// SetSize changes the limit of an existing volume.
func (s *Store) SetSize(name string, size uint64) error {
	i, err := s.inspect(name)
	if err != nil {
		return err
	}
	if i.Project < ProjectMin || i.Project > ProjectMax {
		return fmt.Errorf("directory %s has no project of this agent", name)
	}
	return xfsquota.SetLimit(s.Dev, i.Project, size)
}

// Usage reads the usage and limits of a volume.
func (s *Store) Usage(name string) (xfsquota.Usage, error) {
	i, err := s.inspect(name)
	if err != nil {
		return xfsquota.Usage{}, err
	}
	return xfsquota.GetUsage(s.Dev, i.Project)
}

// Applied returns the hard limit now set on a volume. The bool is false when
// the directory does not exist.
func (s *Store) Applied(name string) (uint64, bool, error) {
	i, err := s.inspect(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if i.Project < ProjectMin || i.Project > ProjectMax {
		return 0, true, nil
	}
	u, err := xfsquota.GetUsage(s.Dev, i.Project)
	if err != nil {
		return 0, true, err
	}
	return u.HardBytes, true, nil
}

// MovedSuffix ends the name of the directory of a volume that is moving away: the source agent renames the
// directory to it when the pod is gone, so a pod that starts on this node finds no path (SPEC 5.5, step 3).
const MovedSuffix = ".moved"

// Rename renames a directory under the base to a name that is not used. The marker and the project of the
// directory stay, so its limit stays too. It never replaces anything.
func (s *Store) Rename(from, to string) error {
	for _, n := range []string{from, to} {
		if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") {
			return fmt.Errorf("bad directory name %q", n)
		}
	}
	if _, err := s.root.Lstat(to); err == nil {
		return fmt.Errorf("directory %s exists", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.root.Rename(from, to)
}

// IncomingPrefix starts the marker of a directory that a move is filling. It holds the UID of
// the PV that is being moved, so the directory is not mistaken for the volume of another PV.
const IncomingPrefix = "incoming:"

// IncomingMarker is the marker of the incoming directory of the move of the PV with this UID.
func IncomingMarker(oldPVUID string) string { return IncomingPrefix + oldPVUID }

// IncomingUID returns the PV UID in the marker of an incoming directory.
func IncomingUID(marker string) (string, bool) {
	uid, ok := strings.CutPrefix(marker, IncomingPrefix)
	return uid, ok && uid != ""
}
