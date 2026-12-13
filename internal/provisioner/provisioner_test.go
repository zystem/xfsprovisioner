package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/api"
)

func sclass(provisioner string, params map[string]string) *storagev1.StorageClass {
	imm := storagev1.VolumeBindingImmediate
	return &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "node-scratch"}, Provisioner: provisioner,
		Parameters: params, VolumeBindingMode: &imm}
}

func claim(mod func(*corev1.PersistentVolumeClaim)) *corev1.PersistentVolumeClaim {
	sc := "node-scratch"
	c := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "logs", UID: types.UID("3fa9c2d1-0000-0000-0000-000000000001"),
			Annotations: map[string]string{api.AnnSize: "10Mi"}},
		Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &sc,
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}},
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func newP(sc *storagev1.StorageClass, objs ...runtime.Object) (*Provisioner, *fake.Clientset, *record.FakeRecorder) {
	cs := fake.NewClientset(objs...)
	rec := record.NewFakeRecorder(20)
	return &Provisioner{Client: cs, Events: rec, Poll: 5 * time.Millisecond,
		Classes: func(n string) (*storagev1.StorageClass, error) {
			if sc == nil || n != sc.Name {
				return nil, apierrors.NewNotFound(storagev1.Resource("storageclasses"), n)
			}
			return sc, nil
		}}, cs, rec
}

func pvs(cs *fake.Clientset) []corev1.PersistentVolume {
	l, _ := cs.CoreV1().PersistentVolumes().List(context.Background(), metav1.ListOptions{})
	return l.Items
}

func events(r *record.FakeRecorder) string {
	var b strings.Builder
	for len(r.Events) > 0 {
		b.WriteString(<-r.Events + "\n")
	}
	return b.String()
}

var okParams = map[string]string{"basePath": "/var/mnt/logs/scratch", "ackWait": "0s"}

func TestCreatesPV(t *testing.T) {
	p, cs, rec := newP(sclass(api.ProvisionerName, okParams))
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil {
		t.Fatal(err)
	}
	l := pvs(cs)
	if len(l) != 1 || l[0].Spec.Local.Path != "/var/mnt/logs/scratch/app_logs_3fa9c2d1" {
		t.Fatalf("%+v", l)
	}
	if !strings.Contains(events(rec), "Provisioning") {
		t.Error("no event")
	}
	// A second pass changes nothing and is not an error.
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil || len(pvs(cs)) != 1 {
		t.Errorf("second pass: %v", err)
	}
}

func TestSkips(t *testing.T) {
	for name, m := range map[string]func(*corev1.PersistentVolumeClaim){
		"bound":    func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = "x" },
		"no class": func(c *corev1.PersistentVolumeClaim) { c.Spec.StorageClassName = nil },
		"deleting": func(c *corev1.PersistentVolumeClaim) { n := metav1.Now(); c.DeletionTimestamp = &n },
		"unknown class": func(c *corev1.PersistentVolumeClaim) {
			s := "other"
			c.Spec.StorageClassName = &s
		},
	} {
		p, cs, _ := newP(sclass(api.ProvisionerName, okParams))
		if err := p.SyncPVC(context.Background(), claim(m)); err != nil || len(pvs(cs)) != 0 {
			t.Errorf("%s: err=%v pvs=%d", name, err, len(pvs(cs)))
		}
	}
	// A class of another provisioner is none of our business.
	p, cs, rec := newP(sclass("ebs.csi.aws.com", okParams))
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil || len(pvs(cs)) != 0 || events(rec) != "" {
		t.Error("touched a foreign class")
	}
}

func TestRefusalsGiveAnEventAndNoPV(t *testing.T) {
	cases := map[string]func(*corev1.PersistentVolumeClaim){
		"RWO": func(c *corev1.PersistentVolumeClaim) {
			c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
		},
		"bad size": func(c *corev1.PersistentVolumeClaim) { c.Annotations[api.AnnSize] = "x" },
	}
	for n, m := range cases {
		p, cs, rec := newP(sclass(api.ProvisionerName, okParams))
		if err := p.SyncPVC(context.Background(), claim(m)); err != nil {
			t.Errorf("%s: %v (a refusal must not be retried)", n, err)
		}
		if len(pvs(cs)) != 0 || !strings.Contains(events(rec), "ProvisioningFailed") {
			t.Errorf("%s: pv or event wrong", n)
		}
	}
	bad := map[string]string{"basePath": "relative"}
	p, cs, rec := newP(sclass(api.ProvisionerName, bad))
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil || len(pvs(cs)) != 0 || !strings.Contains(events(rec), "basePath") {
		t.Error("bad class parameters")
	}
}

func TestPVOfAnotherClaimIsAnError(t *testing.T) {
	other := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pvc-3fa9c2d1-0000-0000-0000-000000000001"},
		Spec: corev1.PersistentVolumeSpec{ClaimRef: &corev1.ObjectReference{UID: "someone-else"}}}
	p, _, _ := newP(sclass(api.ProvisionerName, okParams), other)
	if err := p.SyncPVC(context.Background(), claim(nil)); err == nil {
		t.Error("no error")
	}
}

func TestAckWaitCompletesWhenAllReadyNodesAck(t *testing.T) {
	params := map[string]string{"basePath": "/b", "ackWait": "5s"}
	p, cs, rec := newP(sclass(api.ProvisionerName, params), mkNode("n1", "true"), mkNode("n2", "true"), mkNode("n3", "false"))
	go func() { // agents answer a little later
		for i := 0; i < 400; i++ {
			time.Sleep(5 * time.Millisecond)
			pv, err := cs.CoreV1().PersistentVolumes().Get(context.Background(), "pvc-3fa9c2d1-0000-0000-0000-000000000001", metav1.GetOptions{})
			if err != nil {
				continue
			}
			pv.Annotations[api.AckKey("n1")] = "10485760"
			pv.Annotations[api.AckKey("n2")] = "10485760"
			if _, err := cs.CoreV1().PersistentVolumes().Update(context.Background(), pv, metav1.UpdateOptions{}); err == nil {
				return
			}
		}
	}()
	start := time.Now()
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("waited %s although both ready nodes acknowledged", time.Since(start))
	}
	if strings.Contains(events(rec), "AckMissing") {
		t.Error("AckMissing although all acknowledged")
	}
}

func TestAckWaitEndsWithAWarningNotAnError(t *testing.T) {
	params := map[string]string{"basePath": "/b", "ackWait": "100ms"}
	p, _, rec := newP(sclass(api.ProvisionerName, params), mkNode("n1", "true"), mkNode("n2", "true"))
	start := time.Now()
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil {
		t.Fatalf("a missing ack is not an error: %v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 2*time.Second {
		t.Errorf("waited %s", d)
	}
	e := events(rec)
	if !strings.Contains(e, "AckMissing") || !strings.Contains(e, "n1") || !strings.Contains(e, "n2") {
		t.Errorf("events: %s", e)
	}
}

func TestSyncPVDeletesReleased(t *testing.T) {
	mk := func(phase corev1.PersistentVolumePhase, policy corev1.PersistentVolumeReclaimPolicy, by string) *corev1.PersistentVolume {
		return &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv1", Annotations: map[string]string{api.AnnProvisionedBy: by}},
			Spec:       corev1.PersistentVolumeSpec{PersistentVolumeReclaimPolicy: policy},
			Status:     corev1.PersistentVolumeStatus{Phase: phase},
		}
	}
	cases := []struct {
		name string
		pv   *corev1.PersistentVolume
		gone bool
	}{
		{"released", mk(corev1.VolumeReleased, corev1.PersistentVolumeReclaimDelete, api.ProvisionerName), true},
		{"bound", mk(corev1.VolumeBound, corev1.PersistentVolumeReclaimDelete, api.ProvisionerName), false},
		{"retain", mk(corev1.VolumeReleased, corev1.PersistentVolumeReclaimRetain, api.ProvisionerName), false},
		{"foreign", mk(corev1.VolumeReleased, corev1.PersistentVolumeReclaimDelete, "someone"), false},
	}
	for _, c := range cases {
		p, cs, _ := newP(nil, c.pv.DeepCopy())
		if err := p.SyncPV(context.Background(), c.pv); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if gone := len(pvs(cs)) == 0; gone != c.gone {
			t.Errorf("%s: deleted=%v want %v", c.name, gone, c.gone)
		}
	}
	// Already gone is fine.
	p, _, _ := newP(nil)
	if err := p.SyncPV(context.Background(), mk(corev1.VolumeReleased, corev1.PersistentVolumeReclaimDelete, api.ProvisionerName)); err != nil {
		t.Errorf("missing PV: %v", err)
	}
}

func wffc(sc *storagev1.StorageClass) *storagev1.StorageClass {
	m := storagev1.VolumeBindingWaitForFirstConsumer
	sc.VolumeBindingMode = &m
	return sc
}

func mkNode(name, ready string) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{api.LabelHostname: name + ".h"}}}
	if ready != "" {
		n.Labels[api.LabelReady] = ready
	}
	return n
}

func chosen(name string) func(*corev1.PersistentVolumeClaim) {
	return func(c *corev1.PersistentVolumeClaim) { c.Annotations[api.AnnSelectedNode] = name }
}

func TestWaitForFirstConsumerPinsToTheChosenNode(t *testing.T) {
	p, cs, _ := newP(wffc(sclass(api.ProvisionerName, okParams)), mkNode("w2", "true"))
	// The scheduler has not chosen: nothing is made, nothing is said.
	if err := p.SyncPVC(context.Background(), claim(nil)); err != nil || len(pvs(cs)) != 0 {
		t.Fatalf("before the choice: err=%v pvs=%d", err, len(pvs(cs)))
	}
	if err := p.SyncPVC(context.Background(), claim(chosen("w2"))); err != nil {
		t.Fatal(err)
	}
	l := pvs(cs)
	if len(l) != 1 || l[0].Annotations[api.AnnNode] != "w2" {
		t.Fatalf("%+v", l)
	}
	found := false
	for _, e := range l[0].Spec.NodeAffinity.Required.NodeSelectorTerms[0].MatchExpressions {
		found = found || (e.Key == api.LabelHostname && e.Values[0] == "w2.h")
	}
	if !found {
		t.Errorf("no hostname term: %+v", l[0].Spec.NodeAffinity)
	}
}

func TestImmediateStaysFloating(t *testing.T) {
	p, cs, _ := newP(sclass(api.ProvisionerName, okParams))
	if err := p.SyncPVC(context.Background(), claim(chosen("w2"))); err != nil {
		t.Fatal(err)
	}
	l := pvs(cs)
	if len(l) != 1 || l[0].Annotations[api.AnnNode] != "" {
		t.Fatalf("%+v", l)
	}
}

func TestChosenNodeNotReadyClearsTheChoice(t *testing.T) {
	for name, n := range map[string]*corev1.Node{"label false": mkNode("w2", "false"), "no label": mkNode("w2", ""), "gone": nil} {
		var objs []runtime.Object
		if n != nil {
			objs = append(objs, n)
		}
		pvc := claim(chosen("w2"))
		objs = append(objs, pvc)
		p, cs, rec := newP(wffc(sclass(api.ProvisionerName, okParams)), objs...)
		if err := p.SyncPVC(context.Background(), pvc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(pvs(cs)) != 0 {
			t.Errorf("%s: made a PV", name)
		}
		got, err := cs.CoreV1().PersistentVolumeClaims("app").Get(context.Background(), "logs", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, still := got.Annotations[api.AnnSelectedNode]; still {
			t.Errorf("%s: the scheduler's choice was not cleared", name)
		}
		if !strings.Contains(events(rec), "NodeNotReady") {
			t.Errorf("%s: no event", name)
		}
	}
}

func TestWaitForFirstConsumerRefusesABadClaimBeforeTheChoice(t *testing.T) {
	p, cs, rec := newP(wffc(sclass(api.ProvisionerName, okParams)))
	err := p.SyncPVC(context.Background(), claim(func(c *corev1.PersistentVolumeClaim) {
		c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	}))
	if err != nil || len(pvs(cs)) != 0 || !strings.Contains(events(rec), "ProvisioningFailed") {
		t.Errorf("err=%v", err)
	}
}

func TestPinnedWaitsForOneAck(t *testing.T) {
	p, cs, _ := newP(wffc(sclass(api.ProvisionerName, okParams)), mkNode("w2", "true"), mkNode("w3", "true"))
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv", Annotations: map[string]string{api.AnnNode: "w2"}}}
	if _, err := cs.CoreV1().PersistentVolumes().Create(context.Background(), pv, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := p.missingAcks(context.Background(), "pv"); len(got) != 1 || got[0] != "w2" {
		t.Errorf("missing %v, want only the pinned node", got)
	}
	pv.Annotations[api.AckKey("w2")] = "1"
	if _, err := cs.CoreV1().PersistentVolumes().Update(context.Background(), pv, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := p.missingAcks(context.Background(), "pv"); len(got) != 0 {
		t.Errorf("missing %v after the ack of the pinned node", got)
	}
}

func TestPinnedAcceptsReadWriteOnceAndFloatingDoesNot(t *testing.T) {
	rwo := func(c *corev1.PersistentVolumeClaim) {
		c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	}
	p, cs, _ := newP(wffc(sclass(api.ProvisionerName, okParams)), mkNode("w2", "true"))
	c := claim(rwo)
	c.Annotations[api.AnnSelectedNode] = "w2"
	if err := p.SyncPVC(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if l := pvs(cs); len(l) != 1 || l[0].Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Fatalf("%+v", l)
	}
	p, cs, rec := newP(sclass(api.ProvisionerName, okParams))
	if err := p.SyncPVC(context.Background(), claim(rwo)); err != nil || len(pvs(cs)) != 0 || !strings.Contains(events(rec), "ReadWriteOncePod") {
		t.Errorf("floating accepted ReadWriteOnce: err=%v", err)
	}
}
