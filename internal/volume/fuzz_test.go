package volume

import (
	"strconv"
	"testing"
)

// The size comes from an annotation of a PVC, which any user of the namespace can write (and from StorageClass parameters).
func FuzzParseSize(f *testing.F) {
	for _, s := range []string{"500Mi", "2G", "1048576", "4096", "0", "-1", "1.5", "1e3", "", " 1Mi ", "9Ei", "1Ki", "1k", "0.5Gi",
		"9223372036854775807", "9223372036854775808", "1Pi", "1E", "1000000000000000000", "1125899906842624", "1125899906842625", "2Pi", "100m", "1E", "+5Mi", "5Mi\n", "٣"} {
		f.Add(s, uint64(0))
		f.Add(s, uint64(1<<30))
	}
	f.Fuzz(func(t *testing.T, s string, max uint64) {
		v, err := ParseSize(s, max)
		if err != nil {
			return
		}
		if v == 0 {
			t.Fatalf("ParseSize(%q, %d) accepted a size of zero", s, max)
		}
		if v > MaxSize {
			t.Fatalf("ParseSize(%q, %d) = %d, above MaxSize", s, max, v)
		}
		if max > 0 && v > max {
			t.Fatalf("ParseSize(%q, %d) = %d, above the maximum", s, max, v)
		}
		// what was accepted, written as a plain number, is accepted again and gives the same value
		again, err := ParseSize(strconv.FormatUint(v, 10), max)
		if err != nil || again != v {
			t.Fatalf("ParseSize(%q) = %d, but its decimal form gave %d, %v", s, v, again, err)
		}
	})
}
