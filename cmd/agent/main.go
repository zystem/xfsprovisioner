// Command agent runs on every node. It checks that the node can give out
// quota directories, makes the directory of every PV of the class, writes the
// acknowledgement on the PV, and keeps the node's "ready" label true to that.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcore "k8s.io/client-go/kubernetes/typed/core/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/agent"
	"github.com/zystem/xfsprovisioner/internal/class"
	"github.com/zystem/xfsprovisioner/internal/door"
	"github.com/zystem/xfsprovisioner/internal/nodelabel"
	"github.com/zystem/xfsprovisioner/internal/observe"
	"github.com/zystem/xfsprovisioner/internal/preflight"
	"github.com/zystem/xfsprovisioner/internal/volume"
)

func main() {
	// "agent rsh" is the remote shell of rsync in a move (SPEC 6.9): it connects to the
	// door of the target node. It takes no flags; rsync passes the host and the command.
	if len(os.Args) > 1 && os.Args[1] == "rsh" {
		if err := door.RshFromEnv(context.Background(), os.Getenv, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "agent rsh:", err)
			os.Exit(1)
		}
		return
	}
	var (
		node        = flag.String("node-name", os.Getenv("NODE_NAME"), "name of this node (default: $NODE_NAME)")
		className   = flag.String("storage-class", "node-scratch", "name of the StorageClass, or several names separated by commas; their parameters are read once at start and must be the same")
		base        = flag.String("base-path", "", "with --once only: the directory to check")
		mountpt     = flag.String("expected-mountpoint", "", "mount point of the volume that must hold basePath; detects a stale mount view (default: not checked)")
		minFree     = flag.Float64("min-free-percent", 10, "least free space of the file system, in percent; 0 turns the check off")
		interval    = flag.Duration("interval", 30*time.Second, "time between full passes")
		label       = flag.String("label", "xfsprovisioner.example/ready", "node label set to true or false")
		devDir      = flag.String("dev-dir", "/run/xfsprovisioner", "where a block device node is made when /dev has none")
		kubecfg     = flag.String("kubeconfig", "", "path of a kubeconfig; empty means in-cluster")
		metrics     = flag.String("metrics-addr", ":9090", "address of /metrics, /healthz and /readyz; empty turns the server off")
		metricsCert = flag.String("metrics-tls-cert", "", "certificate file for HTTPS on --metrics-addr; with --metrics-tls-key; both empty: plain HTTP")
		metricsKey  = flag.String("metrics-tls-key", "", "key file for HTTPS on --metrics-addr; read again when the files change")
		doorAddr    = flag.String("door-addr", "", "address of the door for moving a volume here, such as :8443; empty means no door (a move to this node is then not possible)")
		doorSA      = flag.String("door-service-account", "", "namespace/name of the ServiceAccount of the agents: only a pod with it may open the door")
		rsyncPath   = flag.String("rsync", "/usr/bin/rsync", "the rsync binary that the door runs")
		doorTemp    = flag.String("door-temp-dir", "/run/xfsprovisioner/door", "where the door puts the configuration of a session")
		moveToken   = flag.String("move-token-file", "/var/run/secrets/xfsprovisioner-move/token", "a projected ServiceAccount token with the audience xfsprovisioner-move, which this agent sends to the door of the target node when it moves a volume away")
		once        = flag.Bool("once", false, "run one preflight on --base-path, print the result and exit (0 only when ready)")
	)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if *once {
		if *base == "" {
			log.Error("--once needs --base-path")
			os.Exit(2)
		}
		r := preflight.Check(preflight.Config{Base: *base, ExpectedMountpoint: *mountpt, MinFreePercent: *minFree, DevDir: *devDir})
		log.Info("preflight", "reason", r.Reason, "dev", r.Dev, "size", r.Size, "free", r.Free, "error", r.Err)
		if r.Reason != preflight.OK {
			os.Exit(1)
		}
		return
	}
	if *node == "" {
		log.Error("--node-name or $NODE_NAME is required")
		os.Exit(2)
	}

	rc, err := restConfig(*kubecfg)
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

	names := strings.Split(*className, ",")
	var params class.Params
	for i, name := range names {
		sc, err := cs.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			log.Error("read StorageClass", "name", name, "error", err)
			os.Exit(1)
		}
		p, err := class.Parse(sc.Parameters, func(s string) (uint64, error) { return volume.ParseSize(s, 0) })
		if err != nil {
			log.Error("StorageClass parameters", "name", name, "error", err)
			os.Exit(1)
		}
		if i == 0 {
			params = p
		} else if p != params {
			log.Error("StorageClass parameters differ", "name", name, "first", names[0])
			os.Exit(1)
		}
	}

	met := observe.NewAgent()
	metricsTLS, err := observe.TLSFromFlags(*metricsCert, *metricsKey)
	if err != nil {
		log.Error("metrics TLS flags", "error", err)
		os.Exit(1)
	}
	if *metrics != "" {
		go func() {
			h := observe.Handler(met.Reg, func() error { return met.Ready(time.Now(), 3**interval+30*time.Second) })
			if err := observe.Serve(ctx, *metrics, h, log, metricsTLS); err != nil {
				log.Error("metrics server", "error", err)
				stop()
			}
		}()
	}

	bc := record.NewBroadcaster()
	bc.StartRecordingToSink(&typedcore.EventSinkImpl{Interface: cs.CoreV1().Events("")})
	defer bc.Shutdown()
	rec := bc.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "xfsprovisioner-agent", Host: *node})

	// Wake the loop when a PV or a PVC changes, so a new volume does not wait
	// for the next tick.
	kick := make(chan struct{}, 1)
	wake := cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { poke(kick) },
		UpdateFunc: func(_, _ any) { poke(kick) },
	}
	f := informers.NewSharedInformerFactory(cs, 10*time.Minute)
	pvInf := f.Core().V1().PersistentVolumes()
	pvcInf := f.Core().V1().PersistentVolumeClaims()
	for _, i := range []cache.SharedIndexInformer{pvInf.Informer(), pvcInf.Informer()} {
		if _, err := i.AddEventHandler(wake); err != nil {
			log.Error("informer", "error", err)
			os.Exit(1)
		}
	}
	// Only the pods of this node, to know which volumes are in use.
	pf2 := informers.NewSharedInformerFactoryWithOptions(cs, 10*time.Minute, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", *node).String()
	}))
	podInf := pf2.Core().V1().Pods()
	podInf.Informer()
	f.Start(ctx.Done())
	pf2.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), pvInf.Informer().HasSynced, pvcInf.Informer().HasSynced, podInf.Informer().HasSynced) {
		log.Error("caches did not sync")
		os.Exit(1)
	}

	set := nodelabel.Setter{Client: cs, Node: *node, Key: *label}
	pf := preflight.Config{Base: params.BasePath, ExpectedMountpoint: *mountpt, MinFreePercent: *minFree, DevDir: *devDir}
	var fsSize, fsFree uint64
	ag := &agent.Agent{Node: *node, ClassName: names[0], AlsoClasses: names[1:], Params: params, Client: cs, Events: rec, FSSize: func() uint64 { return fsSize }, FSFree: func() uint64 { return fsFree }, DoorSA: *doorSA, Log: log,
		PodsUsing: func() (map[string]bool, error) { return podsUsing(podInf.Lister()) }}
	if *doorAddr != "" {
		ag.Background = ctx
		ag.Push = pusher(cs, *rsyncPath, *moveToken)
	}
	synced := false // the first full pass finished without an error

	if *doorAddr != "" {
		if err := startDoor(ctx, log, cs, *node, *doorAddr, *rsyncPath, *doorTemp, ag); err != nil {
			log.Error("door", "error", err)
			os.Exit(1)
		}
	}

	tick := time.NewTicker(*interval)
	defer tick.Stop()
	var r preflight.Result
	var checkedAt time.Time
	for {
		met.Beat(time.Now())
		// The preflight writes a probe file, so a burst of PV changes reuses
		// the last result; the timer always runs a fresh one.
		if time.Since(checkedAt) >= *interval/2 {
			r = preflight.Check(pf)
			checkedAt = time.Now()
			fsSize, fsFree = r.Size, r.Free
			if r.Reason != preflight.OK {
				log.Warn("preflight failed", "reason", r.Reason, "error", r.Err)
				met.CountPreflight(r.Reason)
			}
		}
		// A volume is made only when the file system is fit; LowSpace still
		// lets existing volumes be kept in order.
		if r.Reason == preflight.OK || r.Reason == preflight.LowSpace {
			synced = pass(ctx, log, ag, met, pvInf.Lister(), r.Dev, params.BasePath) || synced
		}
		ready := r.Reason == preflight.OK && synced
		met.Preflight(r, ready)
		if changed, err := set.Set(ctx, ready); err != nil {
			log.Error("set node label", "error", err)
		} else if changed {
			log.Info("node label changed", "label", *label, "ready", ready)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			checkedAt = time.Time{}
		case <-kick:
		}
	}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// pass makes the directories of all PVs. It returns true when every PV was
// handled without an error.
func pass(ctx context.Context, log *slog.Logger, ag *agent.Agent, met *observe.Agent, pvs corelisters.PersistentVolumeLister, dev, base string) bool {
	st, err := volume.Open(base, dev)
	if err != nil {
		log.Error("open base path", "error", err)
		return false
	}
	defer func() { _ = st.Close() }()
	ag.Volumes = st
	list, err := pvs.List(labels.Everything())
	if err != nil {
		log.Error("list PVs", "error", err)
		return false
	}
	start := time.Now()
	res := ag.SyncAll(ctx, list)
	met.Pass(res, time.Since(start), time.Now())
	for _, e := range res.Errors {
		log.Error("volume", "error", e)
	}
	log.Debug("pass", "applied", res.Applied, "errors", len(res.Errors))
	return len(res.Errors) == 0
}

func restConfig(path string) (*rest.Config, error) {
	if path != "" {
		return clientcmd.BuildConfigFromFlags("", path)
	}
	return rest.InClusterConfig()
}

// podsUsing lists the PVCs ("namespace/name") that a pod of this node uses. A
// finished pod uses nothing.
func podsUsing(l corelisters.PodLister) (map[string]bool, error) {
	pods, err := l.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil {
				out[p.Namespace+"/"+v.PersistentVolumeClaim.ClaimName] = true
			}
			if v.Ephemeral != nil { // the claim of a generic ephemeral volume
				out[p.Namespace+"/"+p.Name+"-"+v.Name] = true
			}
		}
	}
	return out, nil
}

// startDoor opens the door of this node: the TLS listener that lets the agent of another node write
// into the incoming directory of a volume that moves here (SPEC 6.9). Its certificate is made now and
// its fingerprint is published on the Node, so a restart changes both together.
func startDoor(ctx context.Context, log *slog.Logger, cs kubernetes.Interface, node, addr, rsync, temp string, ag *agent.Agent) error {
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return err
	}
	cert, pin, err := door.NewCertificate(time.Now(), 365*24*time.Hour)
	if err != nil {
		return err
	}
	ln, err := door.Listen(addr, cert)
	if err != nil {
		return err
	}
	_, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return err
	}
	if err := door.Publish(ctx, cs, node, pin, port); err != nil {
		_ = ln.Close()
		return err
	}
	srv := &door.Server{Reviewer: door.KubeReviewer{Client: cs, Audience: door.Audience}, Authorize: ag.AuthorizeMove,
		RsyncPath: rsync, TempDir: temp, Log: log}
	go func() {
		if err := srv.Serve(ctx, ln); err != nil {
			log.Error("door stopped", "error", err)
		}
	}()
	log.Info("door open", "addr", ln.Addr().String(), "fingerprint", pin)
	return nil
}

// pusher is the client of the door for the agent as the source of a move (SPEC 6.9): rsync, with this binary as
// its remote shell. A node that runs without the door can neither receive nor send a volume.
func pusher(cs kubernetes.Interface, rsync, tokenFile string) func(context.Context, agent.PushRequest) (string, error) {
	return func(ctx context.Context, r agent.PushRequest) (string, error) {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		addr, pin, err := door.Lookup(ctx, cs, r.Target)
		if err != nil {
			return "", err
		}
		return door.Push(ctx, door.PushConfig{Rsync: rsync, Self: self, Addr: addr, Pin: pin, TokenFile: tokenFile,
			Volume: r.PV, Src: r.Dir, Checksum: r.Final, Bandwidth: r.Bandwidth, Timeout: 24 * time.Hour})
	}
}
