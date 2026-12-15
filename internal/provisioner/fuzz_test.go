package provisioner

import "testing"

// The journal of a move is an annotation of the PVC; its owner can write anything into it.
func FuzzParseJournal(f *testing.F) {
	for _, s := range []string{
		`{"oldUID":"u","pv":{"metadata":{"name":"pv-a"}}}`, `{}`, ``, `null`, `[]`, `{"oldUID":"","pv":{}}`, `{"oldUID":"u"}`, `{"pv":{"metadata":{"name":"x"}}}`,
		`{"oldUID":1}`, "\x00", `{"oldUID":"u","pv":"x"}`, `{"oldUID":"u","pv":{"metadata":{"name":"pv-a","annotations":{"a":null}}}}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		j, err := parseJournal(raw)
		if err != nil {
			return
		}
		if j.OldUID == "" || j.PV.Name == "" {
			t.Fatalf("parseJournal(%q) accepted a journal with no old UID or no PV name", raw)
		}
	})
}
