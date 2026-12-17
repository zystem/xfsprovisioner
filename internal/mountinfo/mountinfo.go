// Package mountinfo reads /proc/self/mountinfo and finds the mount that
// holds a path.
package mountinfo

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Mount is one line of mountinfo.
type Mount struct {
	Major, Minor uint32
	MountPoint   string
	FSType       string
	Source       string
	// Options holds the mount options and the super-block options together.
	Options map[string]string
}

// Dev returns the device number as "major:minor".
func (m Mount) Dev() string { return fmt.Sprintf("%d:%d", m.Major, m.Minor) }

// Parse reads mountinfo text.
func Parse(r io.Reader) ([]Mount, error) {
	var out []Mount
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		m, err := parseLine(sc.Text())
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, sc.Err()
}

func parseLine(line string) (Mount, error) {
	f := strings.Fields(line)
	// id parent maj:min root mountpoint opts [optional...] - fstype source superopts
	sep := -1
	for i, s := range f {
		if s == "-" {
			sep = i
			break
		}
	}
	if sep < 6 || len(f) < sep+4 {
		return Mount{}, fmt.Errorf("mountinfo: bad line %q", line)
	}
	mm := strings.SplitN(f[2], ":", 2)
	if len(mm) != 2 {
		return Mount{}, fmt.Errorf("mountinfo: bad device %q", f[2])
	}
	maj, err1 := strconv.ParseUint(mm[0], 10, 32)
	min, err2 := strconv.ParseUint(mm[1], 10, 32)
	if err1 != nil || err2 != nil {
		return Mount{}, fmt.Errorf("mountinfo: bad device %q", f[2])
	}
	m := Mount{
		Major:      uint32(maj),
		Minor:      uint32(min),
		MountPoint: unescape(f[4]),
		FSType:     f[sep+1],
		Source:     unescape(f[sep+2]),
		Options:    map[string]string{},
	}
	for _, opts := range []string{f[5], f[sep+3]} {
		for _, o := range strings.Split(opts, ",") {
			k, v, _ := strings.Cut(o, "=")
			m.Options[k] = v
		}
	}
	return m, nil
}

// unescape decodes the octal escapes (\040 for a space) of mountinfo.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Find returns the mount that holds path: the one with the longest mount
// point that is a prefix of the path. Symlinks in path are resolved first.
// A later line wins over an earlier one with the same mount point (a mount
// on top of a mount).
func Find(mounts []Mount, path string) (Mount, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Mount{}, err
	}
	var best Mount
	found := false
	for _, m := range mounts {
		if !within(m.MountPoint, real) {
			continue
		}
		if !found || len(m.MountPoint) >= len(best.MountPoint) {
			best, found = m, true
		}
	}
	if !found {
		return Mount{}, fmt.Errorf("mountinfo: no mount holds %s", real)
	}
	return best, nil
}

func within(mountPoint, path string) bool {
	if mountPoint == "/" {
		return true
	}
	return path == mountPoint || strings.HasPrefix(path, mountPoint+"/")
}

// Self reads /proc/self/mountinfo.
func Self() ([]Mount, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}

// ByMountPoint returns the topmost mount at exactly this mount point.
func ByMountPoint(mounts []Mount, mountPoint string) (Mount, bool) {
	var best Mount
	found := false
	for _, m := range mounts {
		if m.MountPoint == mountPoint {
			best, found = m, true
		}
	}
	return best, found
}

// BlockDevice returns the path of a block device node for the mount. It uses
// the source path when that node exists and has the same device number.
// Otherwise it makes a node in dir with mknod (needs CAP_MKNOD), because a
// container often has no node for a host disk.
func BlockDevice(m Mount, dir string) (string, error) {
	want := unix.Mkdev(m.Major, m.Minor)
	if m.Source != "" {
		var st unix.Stat_t
		if err := unix.Stat(m.Source, &st); err == nil && st.Mode&unix.S_IFMT == unix.S_IFBLK && uint64(st.Rdev) == want {
			return m.Source, nil
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	node := filepath.Join(dir, fmt.Sprintf("dev-%d-%d", m.Major, m.Minor))
	var st unix.Stat_t
	if err := unix.Stat(node, &st); err == nil && st.Mode&unix.S_IFMT == unix.S_IFBLK && uint64(st.Rdev) == want {
		return node, nil
	}
	if want > math.MaxInt {
		return "", fmt.Errorf("device number %d of %s is too big for mknod", want, m.Dev())
	}
	_ = os.Remove(node)
	if err := unix.Mknod(node, unix.S_IFBLK|0o600, int(want)); err != nil {
		return "", fmt.Errorf("mknod %s for device %s: %w", node, m.Dev(), err)
	}
	return node, nil
}
