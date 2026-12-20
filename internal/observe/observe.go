// Package observe serves /metrics, /healthz and /readyz and holds the
// Prometheus metrics of both programs.
package observe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/zystem/xfsprovisioner/internal/agent"
	"github.com/zystem/xfsprovisioner/internal/preflight"
)

// Handler returns the mux: /metrics, /healthz (the process answers) and
// /readyz (ready() returns nil).
func Handler(reg *prometheus.Registry, ready func() error) http.Handler {
	m := http.NewServeMux()
	m.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	m.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	m.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if err := ready(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return m
}

// TLS names the files of the certificate and the key of the metrics server. Both empty: plain HTTP.
type TLS struct {
	CertFile, KeyFile string
}

// TLSFromFlags is nil for both names empty (plain HTTP), the pair for both given, and an error for one only.
func TLSFromFlags(cert, key string) (*TLS, error) {
	switch {
	case cert == "" && key == "":
		return nil, nil
	case cert == "" || key == "":
		return nil, errors.New("--metrics-tls-cert and --metrics-tls-key must be given together")
	}
	return &TLS{CertFile: cert, KeyFile: key}, nil
}

// certReloader gives the certificate to each new connection and reads the files again when either of them changed (a Secret that
// is renewed is written in place by the kubelet), so a renewed certificate needs no restart. A file that cannot be read after the
// first load leaves the last good certificate in use.
type certReloader struct {
	t     TLS
	mu    sync.Mutex
	cert  *tls.Certificate
	stamp [2]time.Time
	sizes [2]int64
}

func (r *certReloader) load() (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stamp [2]time.Time
	var sizes [2]int64
	for i, f := range []string{r.t.CertFile, r.t.KeyFile} {
		st, err := os.Stat(f)
		if err != nil {
			if r.cert != nil {
				return r.cert, nil
			}
			return nil, err
		}
		stamp[i], sizes[i] = st.ModTime(), st.Size()
	}
	if r.cert != nil && stamp == r.stamp && sizes == r.sizes {
		return r.cert, nil
	}
	c, err := tls.LoadX509KeyPair(r.t.CertFile, r.t.KeyFile)
	if err != nil {
		if r.cert != nil {
			return r.cert, nil
		}
		return nil, err
	}
	r.cert, r.stamp, r.sizes = &c, stamp, sizes
	return r.cert, nil
}

// Config makes the TLS configuration of the server: TLS 1.2 or later, and the certificate that is read again when it changes.
// It fails when the files cannot be read now, so a wrong path stops the program at the start.
func (t TLS) Config() (*tls.Config, error) {
	if t.CertFile == "" || t.KeyFile == "" {
		return nil, errors.New("the certificate and the key must both be given")
	}
	r := &certReloader{t: t}
	if _, err := r.load(); err != nil {
		return nil, fmt.Errorf("metrics TLS: %w", err)
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return r.load() },
	}, nil
}

// Serve listens on addr until ctx ends. With a non-nil t it serves HTTPS (see TLS), else plain HTTP.
func Serve(ctx context.Context, addr string, h http.Handler, log *slog.Logger, t *TLS) error {
	var cfg *tls.Config
	if t != nil {
		var err error
		if cfg, err = t.Config(); err != nil {
			return err
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, TLSConfig: cfg}
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
	}()
	log.Info("serving metrics and health", "addr", ln.Addr().String(), "tls", cfg != nil)
	if cfg != nil {
		ln = tls.NewListener(ln, cfg)
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Agent holds the metrics of the agent. Per-volume series are made from the
// last snapshot at scrape time, so a removed volume leaves no series.
type Agent struct {
	Reg *prometheus.Registry

	mu         sync.Mutex
	stats      agent.Stats
	haveStats  bool
	ready      bool
	reason     preflight.Reason
	fsSize     uint64
	fsFree     uint64
	lastPass   time.Time
	beat       time.Time
	quotaErrs  map[string]uint64
	reconErrs  uint64
	orphansRm  uint64
	filesPrune uint64

	reconcile prometheus.Histogram
}

var (
	volLabels = []string{"volume", "namespace", "pvc"}

	dUsed       = prometheus.NewDesc("xfsprovisioner_volume_used_bytes", "Bytes used in the volume.", volLabels, nil)
	dLimit      = prometheus.NewDesc("xfsprovisioner_volume_limit_bytes", "Hard limit now set on the volume, in bytes.", volLabels, nil)
	dInodes     = prometheus.NewDesc("xfsprovisioner_volume_used_inodes", "Inodes used in the volume.", volLabels, nil)
	dRequested  = prometheus.NewDesc("xfsprovisioner_volume_requested_limit_bytes", "Limit the PVC asks for, in bytes.", volLabels, nil)
	dOver       = prometheus.NewDesc("xfsprovisioner_volume_over_limit", "1 when usage is above the limit (the limit was lowered below the usage).", volLabels, nil)
	dUnused     = prometheus.NewDesc("xfsprovisioner_volume_unused_seconds", "Seconds since a pod on this node used the volume (since the agent first saw it when it never did).", volLabels, nil)
	dOrphans    = prometheus.NewDesc("xfsprovisioner_orphan_dirs", "Directories whose PV is gone and that wait for orphanTTL.", nil, nil)
	dOrphanAge  = prometheus.NewDesc("xfsprovisioner_orphan_dir_age_seconds", "Age of the oldest orphan directory, in seconds; 0 when there is none.", nil, nil)
	dKept       = prometheus.NewDesc("xfsprovisioner_kept_volumes", "Directories kept as rollback copies of volumes that moved to another node (a PV names them in moved-from).", nil, nil)
	dKeptAge    = prometheus.NewDesc("xfsprovisioner_kept_volume_age_seconds", "Seconds since this agent first saw the oldest rollback copy; 0 when there is none.", nil, nil)
	dReady      = prometheus.NewDesc("xfsprovisioner_node_ready", "1 when the node label ready is true.", nil, nil)
	dReason     = prometheus.NewDesc("xfsprovisioner_node_ready_reason", "1 for the reason of the last preflight.", []string{"reason"}, nil)
	dFSSize     = prometheus.NewDesc("xfsprovisioner_fs_size_bytes", "Size of the file system.", nil, nil)
	dFSFree     = prometheus.NewDesc("xfsprovisioner_fs_free_bytes", "Free bytes of the file system.", nil, nil)
	dOvercommit = prometheus.NewDesc("xfsprovisioner_overcommit_ratio", "Sum of the limits divided by the size of the file system.", nil, nil)
	dQuotaErrs  = prometheus.NewDesc("xfsprovisioner_quota_errors_total", "Quota failures by reason.", []string{"reason"}, nil)
	dReconErrs  = prometheus.NewDesc("xfsprovisioner_reconcile_errors_total", "Volumes that failed in a pass.", nil, nil)
	dOrphansRm  = prometheus.NewDesc("xfsprovisioner_orphans_removed_total", "Orphan directories removed.", nil, nil)
	dPruned     = prometheus.NewDesc("xfsprovisioner_files_pruned_total", "Files removed by maxFileAge.", nil, nil)
	dLastPass   = prometheus.NewDesc("xfsprovisioner_last_pass_timestamp_seconds", "Unix time of the last finished pass.", nil, nil)
)

// NewAgent makes the metrics and registers them.
func NewAgent() *Agent {
	a := &Agent{Reg: prometheus.NewRegistry(), quotaErrs: map[string]uint64{}}
	a.reconcile = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "xfsprovisioner_reconcile_duration_seconds", Help: "Duration of one pass.",
		Buckets: prometheus.ExponentialBuckets(0.005, 4, 8),
	})
	a.Reg.MustRegister(a, a.reconcile)
	return a
}

// Describe implements prometheus.Collector.
func (a *Agent) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{dUsed, dLimit, dInodes, dRequested, dOver, dUnused, dOrphans, dOrphanAge, dKept, dKeptAge,
		dReady, dReason, dFSSize, dFSFree, dOvercommit, dQuotaErrs, dReconErrs, dOrphansRm, dPruned, dLastPass} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (a *Agent) Collect(ch chan<- prometheus.Metric) {
	a.mu.Lock()
	defer a.mu.Unlock()
	g := func(d *prometheus.Desc, v float64, l ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, l...)
	}
	c := func(d *prometheus.Desc, v float64, l ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, v, l...)
	}
	for _, v := range a.stats.Volumes {
		l := []string{v.Name, v.Namespace, v.PVC}
		g(dUsed, float64(v.Used), l...)
		g(dLimit, float64(v.Limit), l...)
		g(dInodes, float64(v.Inodes), l...)
		g(dRequested, float64(v.Requested), l...)
		over := 0.0
		if v.Over {
			over = 1
		}
		g(dOver, over, l...)
		if v.Unused >= 0 {
			g(dUnused, v.Unused.Seconds(), l...)
		}
	}
	g(dOrphans, float64(a.stats.Orphans))
	g(dOrphanAge, a.stats.OldestOrphan.Seconds())
	g(dKept, float64(a.stats.Kept))
	g(dKeptAge, a.stats.OldestKept.Seconds())
	r := 0.0
	if a.ready {
		r = 1
	}
	g(dReady, r)
	for _, rs := range preflight.All {
		v := 0.0
		if a.haveStats && rs == a.reason {
			v = 1
		}
		g(dReason, v, string(rs))
	}
	g(dFSSize, float64(a.fsSize))
	g(dFSFree, float64(a.fsFree))
	if a.fsSize > 0 {
		g(dOvercommit, float64(a.stats.AppliedSum)/float64(a.fsSize))
	}
	for _, k := range []string{"no_quota", "enospc_probe"} {
		c(dQuotaErrs, float64(a.quotaErrs[k]), k)
	}
	c(dReconErrs, float64(a.reconErrs))
	c(dOrphansRm, float64(a.orphansRm))
	c(dPruned, float64(a.filesPrune))
	if !a.lastPass.IsZero() {
		g(dLastPass, float64(a.lastPass.Unix()))
	}
}

// Preflight records the result of a preflight.
func (a *Agent) Preflight(r preflight.Result, ready bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.haveStats = true
	a.reason, a.ready = r.Reason, ready
	a.fsSize, a.fsFree = r.Size, r.Free
}

// CountPreflight adds one to the quota error counter of a failed preflight.
func (a *Agent) CountPreflight(r preflight.Reason) {
	k := ""
	switch r {
	case preflight.NoQuota:
		k = "no_quota"
	case preflight.ProbeFail, preflight.QuotaPerm:
		k = "enospc_probe"
	}
	if k == "" {
		return
	}
	a.mu.Lock()
	a.quotaErrs[k]++
	a.mu.Unlock()
}

// Pass records a finished pass.
func (a *Agent) Pass(res agent.Result, took time.Duration, now time.Time) {
	a.reconcile.Observe(took.Seconds())
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats = res.Stats
	a.lastPass = now
	a.reconErrs += count(len(res.Errors))
	a.orphansRm += count(res.Removed)
	a.filesPrune += count(res.Pruned)
}

// count makes a counter step of a number of things that cannot be below zero.
func count(n int) uint64 {
	if n < 0 {
		return 0
	}
	return uint64(n)
}

// LastPass returns the time of the last finished pass.
func (a *Agent) LastPass() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastPass
}

// Provisioner holds the metrics of the provisioner.
type Provisioner struct {
	Reg        *prometheus.Registry
	Provision  *prometheus.CounterVec
	AckWait    prometheus.Histogram
	AckMissing prometheus.Counter
	Leader     prometheus.Gauge
}

// NewProvisioner makes the metrics and registers them.
func NewProvisioner() *Provisioner {
	p := &Provisioner{
		Reg: prometheus.NewRegistry(),
		Provision: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "xfsprovisioner_provision_total", Help: "PVCs handled, by result (created, refused, error).",
		}, []string{"result"}),
		AckWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "xfsprovisioner_ack_wait_seconds", Help: "Time spent waiting for the acknowledgements of a new PV.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 120},
		}),
		AckMissing: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "xfsprovisioner_ack_missing_nodes", Help: "Nodes that gave no acknowledgement in time, summed over PVs.",
		}),
	}
	p.Leader = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "xfsprovisioner_is_leader", Help: "1 while this replica holds the lease and its caches are synced.",
	})
	for _, r := range []string{"created", "refused", "error"} {
		p.Provision.WithLabelValues(r)
	}
	p.Reg.MustRegister(p.Provision, p.AckWait, p.AckMissing, p.Leader)
	return p
}

// Beat records that the loop of the agent is running.
func (a *Agent) Beat(now time.Time) {
	a.mu.Lock()
	a.beat = now
	a.mu.Unlock()
}

// Ready is nil when the loop has run within maxAge. A loop stuck in a
// pass (a hung disk) stops beating.
func (a *Agent) Ready(now time.Time, maxAge time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.beat.IsZero() {
		return errors.New("the first pass has not started")
	}
	if now.Sub(a.beat) > maxAge {
		return errors.New("the loop has not run for " + now.Sub(a.beat).Round(time.Second).String())
	}
	return nil
}
