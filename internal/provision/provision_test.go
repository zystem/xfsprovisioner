package provision

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
)

var params = class.Params{BasePath: "/var/mnt/logs/scratch", Mode: 0o770}

func pvc(mod func(*corev1.PersistentVolumeClaim)) *corev1.PersistentVolumeClaim {
	c := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "logs-app-0", UID: types.UID("3fa9c2d1-1111-2222-3333-444444444444"),
			Annotations: map[string]string{api.AnnSize: "100Mi"}},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse("1Gi")}},
		},
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func TestNewPV(t *testing.T) {
	sc := &metav1.ObjectMeta{Name: "node-scratch"}
	pv, err := NewPV(pvc(nil), sc, params, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Name != "pvc-3fa9c2d1-1111-2222-3333-444444444444" {
		t.Errorf("name %s", pv.Name)
	}
	if got := pv.Spec.Local.Path; got != "/var/mnt/logs/scratch/app_logs-app-0_3fa9c2d1" {
		t.Errorf("path %s", got)
	}
	// The capacity follows the request, not the limit: a smaller PV is never bound.
	if got := pv.Spec.Capacity[corev1.ResourceStorage]; got.Cmp(resource.MustParse("1Gi")) != 0 {
		t.Errorf("capacity %v, want the request 1Gi", got.String())
	}
	if pv.Annotations[api.AnnSize] != "104857600" || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName {
		t.Errorf("annotations %v", pv.Annotations)
	}
	if len(pv.Spec.AccessModes) != 1 || pv.Spec.AccessModes[0] != corev1.ReadWriteOncePod ||
		pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete || pv.Spec.StorageClassName != "node-scratch" {
		t.Errorf("spec %+v", pv.Spec)
	}
	if r := pv.Spec.ClaimRef; r == nil || r.Name != "logs-app-0" || r.Namespace != "app" || r.UID != pvc(nil).UID {
		t.Errorf("claimRef %+v", r)
	}
	req := pv.Spec.NodeAffinity.Required.NodeSelectorTerms[0].MatchExpressions[0]
	if req.Key != api.LabelReady || req.Operator != corev1.NodeSelectorOpIn || req.Values[0] != "true" {
		t.Errorf("affinity %+v", req)
	}
}

func TestNewPVPinned(t *testing.T) {
	sc := &metav1.ObjectMeta{Name: "node-scratch"}
	pv, err := NewPV(pvc(nil), sc, params, &Pin{Node: "worker-2", Hostname: "w2.example"})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Annotations[api.AnnNode] != "worker-2" {
		t.Errorf("annotations %v", pv.Annotations)
	}
	terms := pv.Spec.NodeAffinity.Required.NodeSelectorTerms
	if len(terms) != 1 || len(terms[0].MatchExpressions) != 2 {
		t.Fatalf("affinity %+v", terms)
	}
	// Both must hold in one term: the node is the pinned one AND it is ready.
	got := map[string]string{}
	for _, e := range terms[0].MatchExpressions {
		if e.Operator != corev1.NodeSelectorOpIn || len(e.Values) != 1 {
			t.Errorf("expression %+v", e)
		}
		got[e.Key] = e.Values[0]
	}
	if got[api.LabelReady] != "true" || got[api.LabelHostname] != "w2.example" {
		t.Errorf("affinity %v", got)
	}
	// A floating volume has no pin.
	fl, _ := NewPV(pvc(nil), sc, params, nil)
	if _, ok := fl.Annotations[api.AnnNode]; ok {
		t.Error("a floating PV carries a node annotation")
	}
}

func TestInitialSizeFallsBackToRequest(t *testing.T) {
	c := pvc(func(c *corev1.PersistentVolumeClaim) { delete(c.Annotations, api.AnnSize) })
	got, err := InitialSize(c, params)
	if err != nil || got != 1<<30 {
		t.Errorf("%d %v", got, err)
	}
}

func TestCheckRefusals(t *testing.T) {
	two := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	block := corev1.PersistentVolumeBlock
	cases := map[string]func(*corev1.PersistentVolumeClaim){
		"RWO": func(c *corev1.PersistentVolumeClaim) { c.Spec.AccessModes = two },
		"two modes": func(c *corev1.PersistentVolumeClaim) {
			c.Spec.AccessModes = append(c.Spec.AccessModes, corev1.ReadWriteOnce)
		},
		"block":    func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeMode = &block },
		"bad size": func(c *corev1.PersistentVolumeClaim) { c.Annotations[api.AnnSize] = "lots" },
		"zero":     func(c *corev1.PersistentVolumeClaim) { c.Annotations[api.AnnSize] = "0" },
		"bad ns":   func(c *corev1.PersistentVolumeClaim) { c.Namespace = "a_b" },
		"bad uid":  func(c *corev1.PersistentVolumeClaim) { c.UID = "x" },
		"no size": func(c *corev1.PersistentVolumeClaim) {
			delete(c.Annotations, api.AnnSize)
			c.Spec.Resources.Requests = nil
		},
	}
	for n, m := range cases {
		if err := Check(pvc(m), params, false); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
	p := params
	p.MaxVolumeSize = 50 << 20
	if err := Check(pvc(nil), p, false); err == nil || !strings.Contains(err.Error(), "maximum") {
		t.Errorf("a size above maxVolumeSize: %v", err)
	}
}

func TestReadWriteOnceOnlyForPinned(t *testing.T) {
	rwo := pvc(func(c *corev1.PersistentVolumeClaim) {
		c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	})
	if err := Check(rwo, params, false); err == nil {
		t.Error("ReadWriteOnce accepted for a floating volume")
	}
	if err := Check(rwo, params, true); err != nil {
		t.Errorf("ReadWriteOnce refused for a pinned volume: %v", err)
	}
	both := pvc(func(c *corev1.PersistentVolumeClaim) {
		c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadWriteOncePod}
	})
	many := pvc(func(c *corev1.PersistentVolumeClaim) {
		c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	})
	for n, c := range map[string]*corev1.PersistentVolumeClaim{"two modes": both, "ReadWriteMany": many} {
		if err := Check(c, params, true); err == nil {
			t.Errorf("%s accepted", n)
		}
	}
	// The PV offers exactly what the claim asks, or it would never be bound.
	pv, err := NewPV(rwo, &metav1.ObjectMeta{Name: "c"}, params, &Pin{Node: "n", Hostname: "n"})
	if err != nil || len(pv.Spec.AccessModes) != 1 || pv.Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Errorf("%v %+v", err, pv)
	}
}

func TestAckKey(t *testing.T) {
	if got := api.AckKey("talos-worker-1"); got != "ack.xfsprovisioner.example/talos-worker-1" {
		t.Error(got)
	}
	long := strings.Repeat("a", 80)
	k := api.AckKey(long)
	if name := k[strings.Index(k, "/")+1:]; len(name) > 63 {
		t.Errorf("name part %d characters", len(name))
	}
	if api.AckKey(long) != k || api.AckKey(long+"b") == k {
		t.Error("long keys must be stable and different")
	}
}
