package api

import (
	"strings"
	"testing"
)

// moved-from is an annotation of a PV; an administrator or a bug can put anything into it.
func FuzzParseMovedFrom(f *testing.F) {
	for _, s := range []string{"n1:dir:uid", "n1:dir.moved:6bf3e0cc", "", ":", "::", "a:b", "a:b:c:d", ":b:c", "a::c", "a:b:", "\x00:\x00:\x00", "node:ns_pvc_ab12cd34:28192188-13e6-4a50-8253-73fbd17d80ff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		node, dir, uid, ok := ParseMovedFrom(v)
		if !ok {
			if node != "" || dir != "" || uid != "" {
				t.Fatalf("ParseMovedFrom(%q) refused but gave %q %q %q", v, node, dir, uid)
			}
			return
		}
		if node == "" || dir == "" || uid == "" || strings.Contains(node+dir+uid, ":") {
			t.Fatalf("ParseMovedFrom(%q) = %q %q %q", v, node, dir, uid)
		}
		if node+":"+dir+":"+uid != v {
			t.Fatalf("ParseMovedFrom(%q): the parts do not make the value again", v)
		}
	})
}
