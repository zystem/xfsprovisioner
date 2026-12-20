package observe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	go func() { done <- Serve(ctx, addr, Handler(prometheus.NewRegistry(), nil), log, nil) }()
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
	if err := Serve(context.Background(), "256.0.0.1:1", http.NewServeMux(), log, nil); err == nil {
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

// writeCert writes a self-signed certificate for 127.0.0.1 and its key; serial tells two certificates apart.
func writeCert(t *testing.T, dir string, serial int64) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "metrics-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool = x509.NewCertPool()
	pool.AddCert(c)
	return certFile, keyFile, pool
}

// serialSeen connects over TLS, checks the certificate against pool and returns the serial number that the server showed.
func serialSeen(t *testing.T, addr string, pool *x509.CertPool) int64 {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("tls dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	return conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
}

// startTLS serves HTTPS with the files, and returns its address and a stop function that checks the end of Serve.
func startTLS(t *testing.T, certFile, keyFile string) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = ln.Addr().String()
	_ = ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() {
		done <- Serve(ctx, addr, Handler(prometheus.NewRegistry(), nil), log, &TLS{CertFile: certFile, KeyFile: keyFile})
	}()
	return addr, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Serve did not stop")
		}
	}
}

func TestServeHTTPSAnswersAndRefusesPlainHTTP(t *testing.T) {
	certFile, keyFile, pool := writeCert(t, t.TempDir(), 1)
	addr, stop := startTLS(t, certFile, keyFile)
	defer stop()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	var resp *http.Response
	var err error
	for i := 0; i < 100; i++ {
		if resp, err = client.Get("https://" + addr + "/healthz"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("https healthz: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	if plain, err := http.Get("http://" + addr + "/healthz"); err == nil { // Go answers 400 to a plain request on a TLS port
		if plain.StatusCode == 200 {
			t.Error("plain HTTP was served on the TLS port")
		}
		_ = plain.Body.Close()
	}
}

func TestServeHTTPSTakesARenewedCertificateAndKeepsTheLastGoodOne(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, pool1 := writeCert(t, dir, 1)
	addr, stop := startTLS(t, certFile, keyFile)
	defer stop()
	var got int64
	for i := 0; i < 100 && got == 0; i++ {
		if c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool1, MinVersion: tls.VersionTLS12}); err == nil {
			got = c.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
			_ = c.Close()
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if got != 1 {
		t.Fatalf("serial %d, want 1", got)
	}
	_, _, pool2 := writeCert(t, dir, 2) // renewed in place, with a modification time that differs
	later := time.Now().Add(time.Minute)
	for _, f := range []string{certFile, keyFile} {
		if err := os.Chtimes(f, later, later); err != nil {
			t.Fatal(err)
		}
	}
	if got := serialSeen(t, addr, pool2); got != 2 {
		t.Errorf("after the renewal the serial is %d, want 2", got)
	}
	if err := os.WriteFile(certFile, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serialSeen(t, addr, pool2); got != 2 {
		t.Errorf("with a broken file the serial is %d, want 2 (the last good one)", got)
	}
}

func TestServeRefusesFilesThatCannotBeRead(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := Serve(context.Background(), "127.0.0.1:0", http.NewServeMux(), log, &TLS{CertFile: "/nonexistent/c", KeyFile: "/nonexistent/k"})
	if err == nil {
		t.Error("missing files were accepted")
	}
}

func TestTLSFromFlags(t *testing.T) {
	if got, err := TLSFromFlags("", ""); got != nil || err != nil {
		t.Errorf("empty: %v %v", got, err)
	}
	if _, err := TLSFromFlags("c", ""); err == nil {
		t.Error("a certificate without a key was accepted")
	}
	if _, err := TLSFromFlags("", "k"); err == nil {
		t.Error("a key without a certificate was accepted")
	}
	if got, err := TLSFromFlags("c", "k"); err != nil || got == nil || got.CertFile != "c" || got.KeyFile != "k" {
		t.Errorf("pair: %v %v", got, err)
	}
}
