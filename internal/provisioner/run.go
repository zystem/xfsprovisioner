package provisioner

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcore "k8s.io/client-go/kubernetes/typed/core/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/observe"
)

// RunConfig is the input of Run.
type RunConfig struct {
	Client         kubernetes.Interface
	Log            *slog.Logger
	LeaseNamespace string
	LeaseName      string
	Workers        int
	// Metrics may be nil. Ready is set true when this replica is the leader
	// and its caches are synced (may be nil).
	Metrics *observe.Provisioner
	Synced  func()
	// EnableMove turns on the move of a volume to another node (SPEC 5.5).
	EnableMove bool
}

// Run starts the leader election and, as leader, the controller. It returns
// when ctx ends or the lease is lost.
func Run(ctx context.Context, c RunConfig) error {
	id, _ := os.Hostname()
	if id == "" {
		id = fmt.Sprintf("pid-%d", os.Getpid())
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: c.LeaseNamespace, Name: c.LeaseName},
		Client:     c.Client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: id},
	}
	done := make(chan error, 1)
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: lock, LeaseDuration: 15 * time.Second, RenewDeadline: 10 * time.Second, RetryPeriod: 2 * time.Second,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) { done <- lead(ctx, c) },
			OnStoppedLeading: func() { c.Log.Warn("lost the lease") },
		},
	})
	if err != nil {
		return err
	}
	go le.Run(ctx)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return nil
	}
}

func lead(ctx context.Context, c RunConfig) error {
	c.Log.Info("became leader")
	bc := record.NewBroadcaster()
	bc.StartRecordingToSink(&typedcore.EventSinkImpl{Interface: c.Client.CoreV1().Events("")})
	defer bc.Shutdown()
	rec := bc.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "xfsprovisioner"})

	f := informers.NewSharedInformerFactory(c.Client, 10*time.Minute)
	pvcs := f.Core().V1().PersistentVolumeClaims()
	pvs := f.Core().V1().PersistentVolumes()
	scs := f.Storage().V1().StorageClasses()
	pvcInf, pvInf, scInf := pvcs.Informer(), pvs.Informer(), scs.Informer()

	p := &Provisioner{Client: c.Client, Events: rec, Classes: func(n string) (*storagev1.StorageClass, error) { return scs.Lister().Get(n) }, Metrics: c.Metrics,
		EnableMove: c.EnableMove}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	defer q.ShutDown()
	p.Requeue = func(key string, after time.Duration) { q.AddAfter(key, after) }
	enq := func(prefix string) cache.ResourceEventHandlerFuncs {
		add := func(o any) {
			if k, err := cache.MetaNamespaceKeyFunc(o); err == nil {
				q.Add(prefix + k)
			}
		}
		return cache.ResourceEventHandlerFuncs{AddFunc: add, UpdateFunc: func(_, n any) { add(n) }}
	}
	if _, err := pvcInf.AddEventHandler(enq("pvc/")); err != nil {
		return err
	}
	if _, err := pvInf.AddEventHandler(enq("pv/")); err != nil {
		return err
	}
	f.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), pvcInf.HasSynced, pvInf.HasSynced, scInf.HasSynced) {
		return fmt.Errorf("caches did not sync")
	}
	if c.Synced != nil {
		c.Synced()
	}
	workers := max(c.Workers, 1)
	for i := 0; i < workers; i++ {
		go wait.UntilWithContext(ctx, func(ctx context.Context) {
			for work(ctx, c.Log, q, p, pvcs.Lister(), pvs.Lister()) {
			}
		}, time.Second)
	}
	<-ctx.Done()
	return nil
}

func work(ctx context.Context, log *slog.Logger, q workqueue.TypedRateLimitingInterface[string], p *Provisioner,
	pvcs corelisters.PersistentVolumeClaimLister, pvs corelisters.PersistentVolumeLister) bool {
	key, quit := q.Get()
	if quit {
		return false
	}
	defer q.Done(key)
	err := syncKey(ctx, key, p, pvcs, pvs)
	if err != nil {
		log.Error("sync", "key", key, "error", err)
		q.AddRateLimited(key)
		return true
	}
	q.Forget(key)
	return true
}

func syncKey(ctx context.Context, key string, p *Provisioner, pvcs corelisters.PersistentVolumeClaimLister, pvs corelisters.PersistentVolumeLister) error {
	kind, rest, _ := strings.Cut(key, "/")
	switch kind {
	case "pvc":
		ns, name, err := cache.SplitMetaNamespaceKey(rest)
		if err != nil {
			return nil
		}
		pvc, err := pvcs.PersistentVolumeClaims(ns).Get(name)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := p.SyncPVC(ctx, pvc.DeepCopy()); err != nil {
			return err
		}
		return p.SyncMove(ctx, pvc.DeepCopy())
	case "pv":
		pv, err := pvs.Get(rest)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := p.SyncPV(ctx, pv.DeepCopy()); err != nil {
			return err
		}
		// The agents write their signals on the PV; the move is driven from the PVC.
		if p.EnableMove && pv.Spec.ClaimRef != nil && hasMoveSign(pv) {
			pvc, err := pvcs.PersistentVolumeClaims(pv.Spec.ClaimRef.Namespace).Get(pv.Spec.ClaimRef.Name)
			if apierrors.IsNotFound(err) {
				return nil
			}
			if err != nil {
				return err
			}
			return p.SyncMove(ctx, pvc.DeepCopy())
		}
	}
	return nil
}

// hasMoveSign says whether a PV carries anything of a move.
func hasMoveSign(pv *corev1.PersistentVolume) bool {
	for _, k := range []string{api.AnnMoveTarget, api.AnnMoveState, api.AnnMoveError, api.AnnMovePassesDone,
		api.AnnMoveSourceIdle, api.AnnMoveFinalDone, api.AnnMovedFrom} {
		if pv.Annotations[k] != "" {
			return true
		}
	}
	return false
}
