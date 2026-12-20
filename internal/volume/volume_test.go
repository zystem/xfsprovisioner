package volume

import (
	"strings"
	"testing"
	"time"
)

func TestDirName(t *testing.T) {
	got, err := DirName("app", "logs-app-1", "3fa9c2d1-aaaa-bbbb-cccc-dddddddddddd")
	if err != nil || got != "app_logs-app-1_3fa9c2d1" {
		t.Fatalf("got %q, %v", got, err)
	}
	bad := [][3]string{
		{"", "p", "3fa9c2d1-aa"},
		{"a_b", "p", "3fa9c2d1-aa"},
		{"ns", "../x", "3fa9c2d1-aa"},
		{"ns", "a/b", "3fa9c2d1-aa"},
		{"ns", "P", "3fa9c2d1-aa"},
		{"ns", "p", "short"},
		{"ns", "p", "zzzzzzzz-aa"},
		{"ns", "", "3fa9c2d1-aa"},
	}
	for _, b := range bad {
		if n, err := DirName(b[0], b[1], b[2]); err == nil {
			t.Errorf("DirName(%q,%q,%q)=%q, want an error", b[0], b[1], b[2], n)
		}
	}
}

func TestParseSize(t *testing.T) {
	ok := map[string]uint64{"1024": 1024, "500Mi": 500 << 20, "2G": 2_000_000_000, " 1Gi ": 1 << 30, "512": 512}
	for in, want := range ok {
		got, err := ParseSize(in, 0)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q)=%d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1Gi", "abc", "1.5", "100m", "511", "1Gix"} {
		if v, err := ParseSize(in, 0); err == nil {
			t.Errorf("ParseSize(%q)=%d, want an error", in, v)
		}
	}
	if _, err := ParseSize("2Gi", 1<<30); err == nil {
		t.Error("a value above the maximum was accepted")
	}
	if _, err := ParseSize("1Gi", 1<<30); err != nil {
		t.Errorf("a value equal to the maximum was refused: %v", err)
	}
}

func TestNextProject(t *testing.T) {
	infos := []Info{{Project: ProjectMin}, {Project: ProjectMin + 1}, {Project: ProjectMin + 3}, {Project: 7}}
	got, err := NextProject(infos)
	if err != nil || got != ProjectMin+2 {
		t.Errorf("got %d,%v want %d", got, err, ProjectMin+2)
	}
	if got, _ := NextProject(nil); got != ProjectMin {
		t.Errorf("empty: got %d", got)
	}
}

func TestProbeIDNeverGiven(t *testing.T) {
	if ProbeProject != ProjectMax {
		t.Fatal("probe ID moved")
	}
	// The kubelet range starts at 1048577 and must stay below ours.
	if ProjectMin <= 1048577 {
		t.Fatal("ranges overlap")
	}
}

func TestDuplicates(t *testing.T) {
	d := Duplicates([]Info{
		{Name: "a", Project: ProjectMin}, {Name: "b", Project: ProjectMin},
		{Name: "c", Project: ProjectMin + 1}, {Name: "d", Project: 0}, {Name: "e", Project: 0},
	})
	if len(d) != 1 || len(d[ProjectMin]) != 2 {
		t.Errorf("got %v", d)
	}
}

// An exponent that the library does not end for is refused at once (the failing input of the weekly fuzz run of 2026-12-16 is in
// testdata/fuzz/FuzzParseSize); the exponents that a size can use, and the suffixes "E" and "Ei", are as they were.
func TestParseSizeExponents(t *testing.T) {
	for _, s := range []string{"11E5899906842824", "11E-5899906842824", "1E+99999", "1e1001", "1E00001001"} {
		done := make(chan error, 1)
		go func() { _, err := ParseSize(s, 0); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%q accepted", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("ParseSize(%q) did not return in 5 s", s)
		}
	}
	for s, want := range map[string]uint64{"5e6": 5000000, "1000E3": 1000000, "0.5e7": 5000000, "5000000E-0": 5000000} {
		if got, err := ParseSize(s, 0); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", s, got, err, want)
		}
	}
	if _, err := ParseSize("1E", 0); err == nil || strings.Contains(err.Error(), "exponent") {
		t.Errorf("1E (an exabyte, above the limit) must be refused for its size, not as an exponent: %v", err)
	}
}
