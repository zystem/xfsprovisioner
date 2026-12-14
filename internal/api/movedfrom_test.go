package api

import "testing"

func TestParseMovedFrom(t *testing.T) {
	good := map[string][3]string{
		"n1:app_pvc_uid:6f1c": {"n1", "app_pvc_uid", "6f1c"},
	}
	for in, want := range good {
		n, d, u, ok := ParseMovedFrom(in)
		if !ok || n != want[0] || d != want[1] || u != want[2] {
			t.Errorf("%q: got %q %q %q %v", in, n, d, u, ok)
		}
	}
	for _, in := range []string{"", "n1", "n1:d", "n1:d:", ":d:u", "n1::u", "n1:d:u:extra"} {
		if _, _, _, ok := ParseMovedFrom(in); ok {
			t.Errorf("%q must be refused", in)
		}
	}
}
