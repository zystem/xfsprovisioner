package provisioner

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	"github.com/zystem/xfsprovisioner/internal/api"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Run takes the lease, syncs the caches, makes the PV of a PVC that exists,
// and returns nil when the context ends.
func TestRunBecomesLeaderAndProvisions(t *testing.T) {
	cs := fake.NewClientset(sclass(api.ProvisionerName, okParams), claim(nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	synced := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, RunConfig{Client: cs, Log: quiet(), LeaseNamespace: "kube-system", LeaseName: "xfsprovisioner",
			Workers: 2, Synced: func() { close(synced) }})
	}()
	select {
	case <-synced:
	case <-time.After(20 * time.Second):
		t.Fatal("the caches did not sync: not the leader")
	}
	deadline := time.Now().Add(20 * time.Second)
	for len(pvs(cs)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no PV was made for the PVC")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pv := pvs(cs)[0]; pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Name != "logs" {
		t.Errorf("PV %+v", pv.Spec.ClaimRef)
	}
	if l, err := cs.CoordinationV1().Leases("kube-system").Get(context.Background(), "xfsprovisioner", metav1.GetOptions{}); err != nil || l.Spec.HolderIdentity == nil {
		t.Errorf("no lease holder: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run returned %v after the context ended", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestSyncKeyIgnoresWhatIsGone(t *testing.T) {
	p, _, _ := newP(sclass(api.ProvisionerName, okParams))
	ctx := context.Background()
	f := newListers(t)
	for _, key := range []string{"pvc/app/missing", "pv/missing", "other/x", "pvc/a/b/c", "nokind"} {
		if err := syncKey(ctx, key, p, f.pvcs, f.pvs); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
}

func TestWorkStopsWhenTheQueueIsShutDown(t *testing.T) {
	p, _, _ := newP(sclass(api.ProvisionerName, okParams))
	f := newListers(t)
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	q.Add("pv/missing")
	if !work(context.Background(), quiet(), q, p, f.pvcs, f.pvs) {
		t.Error("work stopped with an item in the queue")
	}
	q.ShutDown()
	if work(context.Background(), quiet(), q, p, f.pvcs, f.pvs) {
		t.Error("work went on after the queue was shut down")
	}
}

func TestParseSize(t *testing.T) {
	if n, err := parseSize("1Mi"); err != nil || n != 1<<20 {
		t.Errorf("%d %v", n, err)
	}
	if _, err := parseSize("0"); err == nil {
		t.Error("zero accepted")
	}
}

type listers struct {
	pvcs corelisters.PersistentVolumeClaimLister
	pvs  corelisters.PersistentVolumeLister
}

// newListers returns synced listers over an empty fake cluster.
func newListers(t *testing.T) listers {
	t.Helper()
	f := informers.NewSharedInformerFactory(fake.NewClientset(), 0)
	pvc, pv := f.Core().V1().PersistentVolumeClaims(), f.Core().V1().PersistentVolumes()
	pvcInf, pvInf := pvc.Informer(), pv.Informer()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	f.Start(stop)
	if !cache.WaitForCacheSync(stop, pvcInf.HasSynced, pvInf.HasSynced) {
		t.Fatal("caches did not sync")
	}
	return listers{pvcs: pvc.Lister(), pvs: pv.Lister()}
}
