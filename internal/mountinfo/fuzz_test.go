package mountinfo

import (
	"strings"
	"testing"
)

// /proc/self/mountinfo is the kernel's, but a mount point or a source can hold any bytes (escaped) that an administrator chose.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue\n",
		"29 22 8:49 / /var/mnt/logs rw,relatime shared:12 - xfs /dev/sdd1 rw,prjquota\n",
		"1 2 3:4 / /a\\040b rw - xfs /dev/x rw\n",
		"", "\n", "- - - - - - - -\n", "1 2 x:y / / rw - xfs a b\n", "1 2 3:4 / / rw -\n",
		strings.Repeat("a ", 100) + "\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		mounts, err := Parse(strings.NewReader(text))
		if err != nil {
			return
		}
		for _, m := range mounts {
			if m.Options == nil {
				t.Fatalf("a mount with no options map: %+v", m)
			}
			_ = m.Dev()
		}
	})
}
