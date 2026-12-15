package door

import (
	"strings"
	"testing"
)

// The path comes from the policy of the agent, but it goes into a configuration file that rsync reads line by line: whatever checkPath
// lets through must stay one line of that file and make no new section.
func FuzzModuleConfigPath(f *testing.F) {
	for _, s := range []string{"/var/mnt/logs/e2e/xfsp-e2e_a_b", "/", "", "a", "/a\nuid = 0", "/a\r[x]", "/a;b", "/a#b", "/a b", "/a//b", "/a/../b", "/a/\x00", "/a\tb", "/é/ü", "/a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, path string) {
		if checkPath(path) != nil {
			return
		}
		conf := ModuleConfig(path)
		var sections, paths int
		for _, line := range strings.Split(conf, "\n") {
			switch {
			case strings.HasPrefix(line, "["):
				sections++
			case strings.HasPrefix(strings.TrimSpace(line), "path = "):
				paths++
				if line != "  path = "+path {
					t.Fatalf("the path line is %q for the path %q", line, path)
				}
			}
		}
		if sections != 1 || paths != 1 {
			t.Fatalf("the path %q made %d sections and %d path lines:\n%s", path, sections, paths, conf)
		}
	})
}
