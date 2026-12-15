package class

import (
	"strconv"
	"testing"
	"time"
)

// The parameters of a StorageClass are written by an administrator; whatever is accepted must be inside the limits that the code relies on.
func FuzzParse(f *testing.F) {
	for _, kv := range [][2]string{
		{"mode", "0770"}, {"mode", "9999"}, {"uid", "-1"}, {"gid", "1000"}, {"maxVolumeSize", "10%"}, {"maxVolumeSize", "0%"}, {"maxVolumeSize", "100Gi"},
		{"orphanTTL", "10m"}, {"orphanTTL", "1s"}, {"maxFileAge", "1h"}, {"ackWait", "2m"}, {"ackWait", "-1s"}, {"movePasses", "10"}, {"movePasses", "11"},
		{"moveQuiet", "15s"}, {"rollbackTTL", "10m"}, {"rollbackTTL", "9m"}, {"moveBandwidth", "50Mi"}, {"moveBandwidth", "lots"}, {"nope", "x"}, {"", ""},
		{"basePath", "/b"}, {"basePath", "/"}, {"basePath", "b"}, {"basePath", "/a/../b"},
	} {
		f.Add(kv[0], kv[1])
	}
	size := func(s string) (uint64, error) { return strconv.ParseUint(s, 10, 64) }
	f.Fuzz(func(t *testing.T, key, value string) {
		p, err := Parse(map[string]string{"basePath": "/b", key: value}, size)
		if err != nil {
			return
		}
		switch {
		case p.BasePath == "" || p.BasePath[0] != '/':
			t.Fatalf("accepted a base path that is not absolute: %q", p.BasePath)
		case p.Mode > 0o777:
			t.Fatalf("mode %o", p.Mode)
		case p.UID < 0 || p.GID < 0:
			t.Fatalf("uid %d gid %d", p.UID, p.GID)
		case p.OrphanTTL < MinOrphanTTL || p.RollbackTTL < MinRollbackTTL:
			t.Fatalf("a TTL below its minimum: orphan %v rollback %v", p.OrphanTTL, p.RollbackTTL)
		case p.MovePasses < 1 || p.MovePasses > 10:
			t.Fatalf("movePasses %d", p.MovePasses)
		case p.MoveQuiet < time.Second || p.MoveQuiet > 10*time.Minute:
			t.Fatalf("moveQuiet %v", p.MoveQuiet)
		case p.AckWait < 0 || p.AckWait > 2*time.Minute:
			t.Fatalf("ackWait %v", p.AckWait)
		case p.MaxVolumePercent < 0 || p.MaxVolumePercent > 100:
			t.Fatalf("maxVolumePercent %v", p.MaxVolumePercent)
		}
	})
}
