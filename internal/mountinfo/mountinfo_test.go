package mountinfo

import (
	"strings"
	"testing"
)

const sample = `81 44 8:6 / /var rw,relatime shared:24 - xfs /dev/sda6 rw,seclabel,inode64,prjquota
105 81 8:49 / /var/mnt/logs rw,nosuid,nodev,noexec,relatime shared:141 - xfs /dev/sdd1 rw,seclabel,inode64,logbufs=8,prjquota
106 81 8:50 / /var/mnt/with\040space rw - ext4 /dev/sde1 rw
107 44 0:30 / /proc rw - proc proc rw
`

func TestParse(t *testing.T) {
	ms, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 4 {
		t.Fatalf("got %d mounts, want 4", len(ms))
	}
	m := ms[1]
	if m.MountPoint != "/var/mnt/logs" || m.FSType != "xfs" || m.Source != "/dev/sdd1" || m.Dev() != "8:49" {
		t.Errorf("bad mount %+v", m)
	}
	if _, ok := m.Options["prjquota"]; !ok {
		t.Error("prjquota missing")
	}
	if v := m.Options["logbufs"]; v != "8" {
		t.Errorf("logbufs=%q", v)
	}
	if ms[2].MountPoint != "/var/mnt/with space" {
		t.Errorf("octal escape not decoded: %q", ms[2].MountPoint)
	}
}

func TestParseBad(t *testing.T) {
	for _, l := range []string{"garbage", "1 2 x:y / / rw - xfs a b", "1 2 8:1 / / rw xfs a b"} {
		if _, err := Parse(strings.NewReader(l + "\n")); err == nil {
			t.Errorf("no error for %q", l)
		}
	}
}

func TestWithin(t *testing.T) {
	cases := []struct {
		mp, p string
		want  bool
	}{
		{"/", "/x", true},
		{"/var", "/var", true},
		{"/var", "/var/mnt", true},
		{"/var", "/variable", false},
		{"/var/mnt/logs", "/var/mnt", false},
	}
	for _, c := range cases {
		if got := within(c.mp, c.p); got != c.want {
			t.Errorf("within(%q,%q)=%v", c.mp, c.p, got)
		}
	}
}

func TestByMountPointTopmost(t *testing.T) {
	ms, _ := Parse(strings.NewReader("1 0 8:1 / /m rw - xfs /dev/a rw\n2 1 8:2 / /m rw - xfs /dev/b rw\n"))
	m, ok := ByMountPoint(ms, "/m")
	if !ok || m.Source != "/dev/b" {
		t.Errorf("topmost mount not chosen: %+v", m)
	}
	if _, ok := ByMountPoint(ms, "/nope"); ok {
		t.Error("found a mount that is not there")
	}
}
