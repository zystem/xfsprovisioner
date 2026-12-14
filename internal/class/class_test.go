package class

import (
	"testing"
	"time"

	"github.com/zystem/xfsprovisioner/internal/volume"
)

func ps(s string) (uint64, error) { return volume.ParseSize(s, 0) }

func TestParseDefaults(t *testing.T) {
	p, err := Parse(map[string]string{"basePath": "/var/mnt/logs/scratch"}, ps)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != 0o770 || p.UID != 0 || p.GID != 0 || p.OrphanTTL != 15*time.Minute || p.AckWait != 10*time.Second || p.MaxVolumePercent != 50 {
		t.Errorf("%+v", p)
	}
	if got := p.MaxBytes(1000); got != 500 {
		t.Errorf("MaxBytes=%d", got)
	}
}

func TestParseValues(t *testing.T) {
	p, err := Parse(map[string]string{
		"basePath": "/b", "mode": "0777", "uid": "1000", "gid": "2000",
		"maxVolumeSize": "2Gi", "orphanTTL": "30m", "ackWait": "0s",
	}, ps)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != 0o777 || p.UID != 1000 || p.GID != 2000 || p.MaxVolumeSize != 2<<30 || p.MaxVolumePercent != 0 ||
		p.OrphanTTL != 30*time.Minute || p.AckWait != 0 {
		t.Errorf("%+v", p)
	}
	if p.MaxBytes(1) != 2<<30 {
		t.Error("absolute maximum not used")
	}
	p, err = Parse(map[string]string{"basePath": "/b", "maxVolumeSize": "25%"}, ps)
	if err != nil || p.MaxVolumePercent != 25 || p.MaxBytes(400) != 100 {
		t.Errorf("%+v %v", p, err)
	}
}

func TestParseRefusals(t *testing.T) {
	bad := []map[string]string{
		{},
		{"basePath": "relative"},
		{"basePath": "/"},
		{"basePath": "/a/../b"},
		{"basePath": "/a/"},
		{"basePath": "/a", "mode": "0778"},
		{"basePath": "/a", "mode": "01777"},
		{"basePath": "/a", "uid": "-1"},
		{"basePath": "/a", "gid": "x"},
		{"basePath": "/a", "maxVolumeSize": "0%"},
		{"basePath": "/a", "maxVolumeSize": "101%"},
		{"basePath": "/a", "maxVolumeSize": "junk"},
		{"basePath": "/a", "orphanTTL": "9m"},
		{"basePath": "/a", "orphanTTL": "soon"},
		{"basePath": "/a", "ackWait": "3m"},
		{"basePath": "/a", "maxFileAge": "30s"},
		{"basePath": "/a", "maxFileAge": "59m"},
		{"basePath": "/a", "maxFileAge": "week"},
		{"basePath": "/a", "typo": "1"},
	}
	for _, m := range bad {
		if _, err := Parse(m, ps); err == nil {
			t.Errorf("accepted %v", m)
		}
	}
}

func TestMaxFileAge(t *testing.T) {
	p, err := Parse(map[string]string{"basePath": "/a"}, ps)
	if err != nil || p.MaxFileAge != 0 {
		t.Fatalf("default %v %v: files must never be removed unless asked", p.MaxFileAge, err)
	}
	p, err = Parse(map[string]string{"basePath": "/a", "maxFileAge": "168h"}, ps)
	if err != nil || p.MaxFileAge != 168*time.Hour {
		t.Errorf("%v %v", p.MaxFileAge, err)
	}
}

func TestMoveParameters(t *testing.T) {
	p, err := Parse(map[string]string{"basePath": "/b"}, ps)
	if err != nil {
		t.Fatal(err)
	}
	if p.MovePasses != 2 || p.MoveQuiet != 15*time.Second || p.RollbackTTL != 24*time.Hour || p.MoveBandwidth != 0 {
		t.Errorf("defaults: %+v", p)
	}
	p, err = Parse(map[string]string{"basePath": "/b", "movePasses": "3", "moveQuiet": "1m", "rollbackTTL": "2h", "moveBandwidth": "50Mi"}, ps)
	if err != nil {
		t.Fatal(err)
	}
	if p.MovePasses != 3 || p.MoveQuiet != time.Minute || p.RollbackTTL != 2*time.Hour || p.MoveBandwidth != 50<<20 {
		t.Errorf("values: %+v", p)
	}
	for k, v := range map[string]string{"moveQuiet": "500ms", "rollbackTTL": "5m", "moveBandwidth": "lots"} {
		if _, err := Parse(map[string]string{"basePath": "/b", k: v}, ps); err == nil {
			t.Errorf("%s=%s must be refused", k, v)
		}
	}
	for _, v := range []string{"0", "11", "x"} {
		if _, err := Parse(map[string]string{"basePath": "/b", "movePasses": v}, ps); err == nil {
			t.Errorf("movePasses=%s must be refused", v)
		}
	}
	if _, err := Parse(map[string]string{"basePath": "/b", "moveQuiet": "11m"}, ps); err == nil {
		t.Error("moveQuiet=11m must be refused")
	}
}
