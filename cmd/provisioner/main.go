// Command provisioner turns PVCs of the class into PVs. Run two replicas if
// wanted: only the holder of the lease works.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/zystem/xfsprovisioner/internal/observe"
	"github.com/zystem/xfsprovisioner/internal/provisioner"
)

func main() {
	var (
		kubecfg     = flag.String("kubeconfig", "", "path of a kubeconfig; empty means in-cluster")
		leaseNS     = flag.String("lease-namespace", os.Getenv("POD_NAMESPACE"), "namespace of the Lease (default: $POD_NAMESPACE)")
		lease       = flag.String("lease-name", "xfsprovisioner", "name of the Lease")
		metrics     = flag.String("metrics-addr", ":9090", "address of /metrics, /healthz and /readyz; empty turns the server off")
		metricsCert = flag.String("metrics-tls-cert", "", "certificate file for HTTPS on --metrics-addr; with --metrics-tls-key; both empty: plain HTTP")
		metricsKey  = flag.String("metrics-tls-key", "", "key file for HTTPS on --metrics-addr; read again when the files change")
		workers     = flag.Int("workers", 4, "parallel syncs; each new PVC may wait up to ackWait")
		move        = flag.Bool("enable-move", false, "drive the move of a volume to another node (annotation move-to on the PVC; experimental, needs agents that copy the data)")
	)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *leaseNS == "" {
		log.Error("--lease-namespace or $POD_NAMESPACE is required")
		os.Exit(2)
	}
	var rc *rest.Config
	var err error
	if *kubecfg != "" {
		rc, err = clientcmd.BuildConfigFromFlags("", *kubecfg)
	} else {
		rc, err = rest.InClusterConfig()
	}
	if err != nil {
		log.Error("kubernetes config", "error", err)
		os.Exit(1)
	}
	cs, err := kubernetes.NewForConfig(rc)
	if err != nil {
		log.Error("kubernetes client", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	m := observe.NewProvisioner()
	metricsTLS, err := observe.TLSFromFlags(*metricsCert, *metricsKey)
	if err != nil {
		log.Error("metrics TLS flags", "error", err)
		os.Exit(1)
	}
	if *metrics != "" {
		// A standby replica is ready by design (a rollout must not wait for the
		// lease); xfsprovisioner_is_leader says which replica works.
		go func() {
			h := observe.Handler(m.Reg, func() error { return nil })
			if err := observe.Serve(ctx, *metrics, h, log, metricsTLS); err != nil {
				log.Error("metrics server", "error", err)
				stop()
			}
		}()
	}
	cfg := provisioner.RunConfig{Client: cs, Log: log, LeaseNamespace: *leaseNS, LeaseName: *lease, Workers: *workers, EnableMove: *move,
		Metrics: m, Synced: func() { m.Leader.Set(1) }}
	if err := provisioner.Run(ctx, cfg); err != nil {
		log.Error("provisioner stopped", "error", err)
		os.Exit(1)
	}
}
