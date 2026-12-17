package observe

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/zystem/xfsprovisioner/internal/agent"
	"github.com/zystem/xfsprovisioner/internal/preflight"
)

func gather(t *testing.T, a *Agent) map[string]int {
	t.Helper()
	mfs, err := a.Reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, mf := range mfs {
		out[mf.GetName()] = len(mf.GetMetric())
	}
	return out
}

func TestVolumeSeriesDisappearWithTheVolume(t *testing.T) {
	a := NewAgent()
	vol := func(n string) agent.VolumeStat {
		return agent.VolumeStat{Name: n, Namespace: "ns", PVC: "c", Used: 10, Limit: 100, Unused: time.Minute}
	}
	a.Pass(agent.Result{Stats: agent.Stats{Volumes: []agent.VolumeStat{vol("a"), vol("b")}}}, time.Second, time.Now())
	if n := gather(t, a)["xfsprovisioner_volume_used_bytes"]; n != 2 {
		t.Fatalf("%d series, want 2", n)
	}
	a.Pass(agent.Result{Stats: agent.Stats{Volumes: []agent.VolumeStat{vol("a")}}}, time.Second, time.Now())
	if n := gather(t, a)["xfsprovisioner_volume_used_bytes"]; n != 1 {
		t.Errorf("%d series after a volume left, want 1", n)
	}
}

func TestUnusedIsOmittedWhenUnknown(t *testing.T) {
	a := NewAgent()
	a.Pass(agent.Result{Stats: agent.Stats{Volumes: []agent.VolumeStat{{Name: "a", Unused: -1}}}}, time.Second, time.Now())
	if n := gather(t, a)["xfsprovisioner_volume_unused_seconds"]; n != 0 {
		t.Errorf("%d series for an unknown value", n)
	}
}

func TestReasonSeriesHasExactlyOneOne(t *testing.T) {
	a := NewAgent()
	a.Preflight(preflight.Result{Reason: preflight.NoQuota, Size: 100, Free: 50}, false)
	a.Pass(agent.Result{Stats: agent.Stats{AppliedSum: 300}}, time.Second, time.Now())
	body := scrape(t, a, "/metrics")
	for _, w := range []string{
		`xfsprovisioner_node_ready_reason{reason="no_prjquota"} 1`,
		`xfsprovisioner_node_ready_reason{reason="ok"} 0`,
		`xfsprovisioner_node_ready 0`,
		`xfsprovisioner_overcommit_ratio 3`,
		`xfsprovisioner_fs_free_bytes 50`,
	} {
		if !strings.Contains(body, w+"\n") {
			t.Errorf("missing line %q", w)
		}
	}
	a.CountPreflight(preflight.NoQuota)
	a.CountPreflight(preflight.LowSpace) // not a quota error
	if !strings.Contains(scrape(t, a, "/metrics"), `xfsprovisioner_quota_errors_total{reason="no_quota"} 1`+"\n") {
		t.Error("quota error not counted")
	}
}

func scrape(t *testing.T, a *Agent, path string) string {
	t.Helper()
	rr := httptest.NewRecorder()
	Handler(a.Reg, func() error { return nil }).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	return rr.Body.String()
}

func TestHealthAndReady(t *testing.T) {
	a := NewAgent()
	now := time.Unix(1_000_000, 0)
	h := Handler(a.Reg, func() error { return a.Ready(now, time.Minute) })
	get := func(p string) int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		return rr.Code
	}
	if get("/healthz") != 200 {
		t.Error("healthz")
	}
	if get("/readyz") != 503 {
		t.Error("ready before the first beat")
	}
	a.Beat(now)
	if get("/readyz") != 200 {
		t.Error("not ready after a beat")
	}
	now = now.Add(2 * time.Minute)
	if get("/readyz") != 503 {
		t.Error("ready although the loop stopped")
	}
	if get("/healthz") != 200 {
		t.Error("healthz must not depend on the loop")
	}
}

func TestProvisionerMetricsHaveAllResults(t *testing.T) {
	p := NewProvisioner()
	p.Provision.WithLabelValues("created").Inc()
	if n := testutil.CollectAndCount(p.Provision); n != 3 {
		t.Errorf("%d series, want created, refused, error", n)
	}
}

func TestServeAnswersAndStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	done := make(chan error, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- Serve(ctx, addr, Handler(prometheus.NewRegistry(), nil), log) }()
	var resp *http.Response
	for i := 0; i < 100; i++ {
		if resp, err = http.Get("http://" + addr + "/healthz"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop")
	}
	if err := Serve(context.Background(), "256.0.0.1:1", http.NewServeMux(), log); err == nil {
		t.Error("a bad address was accepted")
	}
}

func TestLastPass(t *testing.T) {
	a := NewAgent()
	if !a.LastPass().IsZero() {
		t.Error("a pass before the first")
	}
	now := time.Now()
	a.Pass(agent.Result{}, time.Second, now)
	if !a.LastPass().Equal(now) {
		t.Error("LastPass is not the time of the pass")
	}
}
