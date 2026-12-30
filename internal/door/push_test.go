package door

import (
	"context"
	"os"
	"strings"
	"testing"
)

func pushCfg(t *testing.T) PushConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return PushConfig{Rsync: exe, Self: "/app", Addr: "10.0.0.2:8443", Pin: strings.Repeat("ab", 32), TokenFile: "/t/token",
		Volume: "pvc-1", Src: "/data/vols/x"}
}

func TestPushArguments(t *testing.T) {
	c := pushCfg(t)
	got, err := c.Args()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-aHAXS", "--numeric-ids", "--delete", "--partial", "--inplace", "--stats", "--filter=-x user.xfsprovisioner.*", "--rsh=/app rsh",
		"--", "/data/vols/x/", "node::move/"}
	if strings.Join(got, "\x1f") != strings.Join(want, "\x1f") {
		t.Fatalf("args:\n got %q\nwant %q", got, want)
	}
	c.Checksum, c.Bandwidth = true, 5<<20
	got, _ = c.Args()
	line := strings.Join(got, " ")
	if !strings.Contains(line, "--checksum") || !strings.Contains(line, "--bwlimit=5120") {
		t.Errorf("last pass or bandwidth missing: %v", got)
	}
	c.Bandwidth = 10 // less than 1 KiB/s must not turn into "no limit"
	got, _ = c.Args()
	if !strings.Contains(strings.Join(got, " "), "--bwlimit=1") {
		t.Errorf("a small limit became no limit: %v", got)
	}
}

func TestPushRefusesWhatCouldBeAnOption(t *testing.T) {
	for name, mut := range map[string]func(*PushConfig){
		"relative source":   func(c *PushConfig) { c.Src = "data" },
		"source as option":  func(c *PushConfig) { c.Src = "--rsh=evil" },
		"space in the self": func(c *PushConfig) { c.Self = "/a b/app" },
		"no volume":         func(c *PushConfig) { c.Volume = "" },
		"no pin":            func(c *PushConfig) { c.Pin = "" },
	} {
		c := pushCfg(t)
		mut(&c)
		if _, err := c.Args(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestPushRunsRsyncWithTheDoorInTheEnvironment(t *testing.T) {
	t.Setenv("XFSP_DOOR_HELPER", "push")
	out, err := Push(context.Background(), pushCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ENV 10.0.0.2:8443 "+strings.Repeat("ab", 32)+" /t/token pvc-1\n") {
		t.Errorf("environment of rsync: %q", out)
	}
	if !strings.Contains(out, "--filter=-x user.xfsprovisioner.*\x1f--rsh=/app rsh") {
		t.Errorf("arguments of rsync: %q", out)
	}
}

func TestPushFailureCarriesWhatRsyncSaid(t *testing.T) {
	t.Setenv("XFSP_DOOR_HELPER", "push")
	t.Setenv("XFSP_PUSH_FAIL", "1")
	_, err := Push(context.Background(), pushCfg(t))
	if err == nil || !strings.Contains(err.Error(), "BUSY") || !strings.Contains(err.Error(), "exit status 5") {
		t.Fatalf("error: %v", err)
	}
}
