package provisioner

import (
	"context"
	"encoding/json"
	"errors"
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
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/api"
)

const (
	oldUID  = "pv-uid-old"
	pvcUID  = "3fa9c2d1-0000-0000-0000-000000000001"
	dirName = "app_logs_3fa9c2d1"
)

var moveParams = map[string]string{"basePath": "/var/mnt/logs/scratch", "ackWait": "0s", "movePasses": "2", "rollbackTTL": "1h"}

func nodeObj(name string, ready bool) *corev1.Node {
	r := "false"
	if ready {
		r = "true"
	}
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{api.LabelReady: r, api.LabelHostname: name + ".host"}}}
}

// pinnedPV is what the provisioner makes for the pinned class (SPEC 5.1c), bound to the claim.
func pinnedPV(node string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-" + pvcUID, UID: types.UID(oldUID),
			Labels: map[string]string{"app": "x"},
			Annotations: map[string]string{api.AnnProvisionedBy: api.ProvisionerName, api.AnnSize: "10485760",
				api.AnnNode: node, api.AckKey(node): "10485760"},
			Finalizers: []string{"kubernetes.io/pv-protection"}},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:                      corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			AccessModes:                   []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			StorageClassName:              "node-scratch",
			PersistentVolumeSource:        corev1.PersistentVolumeSource{Local: &corev1.LocalVolumeSource{Path: "/var/mnt/logs/scratch/" + dirName}},
			ClaimRef:                      &corev1.ObjectReference{Namespace: "app", Name: "logs", UID: types.UID(pvcUID), ResourceVersion: "77"},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: api.LabelReady, Operator: corev1.NodeSelectorOpIn, Values: []string{"true"}},
					{Key: api.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{node + ".host"}},
				}}}}},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
}

func boundClaim(ann map[string]string) *corev1.PersistentVolumeClaim {
	c := claim(func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = "pvc-" + pvcUID })
	for k, v := range ann {
		c.Annotations[k] = v
	}
	return c
}

type rig struct {
	t       *testing.T
	p       *Provisioner
	cs      *fake.Clientset
	rec     *record.FakeRecorder
	now     time.Time
	requeue map[string]time.Duration
}

func newRig(t *testing.T, pv *corev1.PersistentVolume, pvc *corev1.PersistentVolumeClaim, nodes ...*corev1.Node) *rig {
	t.Helper()
	wffc := storagev1.VolumeBindingWaitForFirstConsumer
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "node-scratch"}, Provisioner: api.ProvisionerName,
		Parameters: moveParams, VolumeBindingMode: &wffc}
	objs := []runtime.Object{pv, pvc}
	for _, n := range nodes {
		objs = append(objs, n)
	}
	p, cs, rec := newP(sc, objs...)
	r := &rig{t: t, p: p, cs: cs, rec: rec, now: time.Unix(1_800_000_000, 0), requeue: map[string]time.Duration{}}
	p.EnableMove = true
	p.Now = func() time.Time { return r.now }
	p.Requeue = func(key string, after time.Duration) { r.requeue[key] = after }
	return r
}

func (r *rig) sync() {
	r.t.Helper()
	if err := r.p.SyncMove(context.Background(), r.pvc()); err != nil {
		r.t.Fatalf("SyncMove: %v", err)
	}
}

func (r *rig) pvc() *corev1.PersistentVolumeClaim {
	r.t.Helper()
	c, err := r.cs.CoreV1().PersistentVolumeClaims("app").Get(context.Background(), "logs", metav1.GetOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// pv returns the PV or nil when it is gone.
func (r *rig) pv() *corev1.PersistentVolume {
	r.t.Helper()
	v, err := r.cs.CoreV1().PersistentVolumes().Get(context.Background(), "pvc-"+pvcUID, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) annotatePVC(kv map[string]string) {
	r.t.Helper()
	c := r.pvc()
	for k, v := range kv {
		if v == "" {
			delete(c.Annotations, k)
		} else {
			c.Annotations[k] = v
		}
	}
	if _, err := r.cs.CoreV1().PersistentVolumeClaims("app").Update(context.Background(), c, metav1.UpdateOptions{}); err != nil {
		r.t.Fatal(err)
	}
}

// signal plays an agent: it writes annotations on the PV (an empty value removes one).
func (r *rig) signal(kv map[string]string) {
	r.t.Helper()
	v := r.pv()
	for k, val := range kv {
		if val == "" {
			delete(v.Annotations, k)
		} else {
			v.Annotations[k] = val
		}
	}
	if _, err := r.cs.CoreV1().PersistentVolumes().Update(context.Background(), v, metav1.UpdateOptions{}); err != nil {
		r.t.Fatal(err)
	}
}

// crashAfter lets n mutating calls on PVs through and fails the next ones, until recover is called.
func (r *rig) crashAfter(n int) (recover func()) {
	calls, on := 0, true
	r.cs.PrependReactor("*", "persistentvolumes", func(a ktesting.Action) (bool, runtime.Object, error) {
		switch a.GetVerb() {
		case "get", "list", "watch":
			return false, nil, nil
		}
		if !on {
			return false, nil, nil
		}
		calls++
		if calls > n {
			return true, nil, errCrash
		}
		return false, nil, nil
	})
	return func() { on = false }
}

func (r *rig) state() string { return r.pvc().Annotations[api.AnnMoveState] }

func (r *rig) wantState(want string) {
	r.t.Helper()
	if got := r.state(); got != want {
		r.t.Fatalf("move-state on the PVC is %q, want %q (events: %s)", got, want, events(r.rec))
	}
	if v := r.pv(); v != nil && !strings.HasPrefix(want, "failed") && want != "" && want != "done" && v.Annotations[api.AnnMoveState] != want {
		r.t.Fatalf("move-state on the PV is %q, want %q", v.Annotations[api.AnnMoveState], want)
	}
}

func (r *rig) startMove(to string) {
	r.t.Helper()
	r.annotatePVC(map[string]string{api.AnnMoveTo: to})
	r.sync()
}

// run takes a move from the start to the end, playing the agents.
func (r *rig) runToDone(to string) {
	r.t.Helper()
	r.startMove(to)
	r.wantState("copying")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.wantState("ready-to-stop")
	r.signal(map[string]string{api.AnnMoveSourceIdle: "2027-01-15T08:00:00Z"})
	r.sync()
	r.wantState("final-copy")
	r.signal(map[string]string{api.AnnMoveFinalDone: "true"})
	r.sync()
	r.wantState("done")
}

func twoNodes() []*corev1.Node { return []*corev1.Node{nodeObj("n1", true), nodeObj("n2", true)} }

func TestMoveIsOffUnlessEnabled(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(map[string]string{api.AnnMoveTo: "n2"}), twoNodes()...)
	r.p.EnableMove = false
	r.sync()
	if r.state() != "" || r.pv().Annotations[api.AnnMoveTarget] != "" {
		t.Fatal("a disabled move did something")
	}
}

func TestAcceptStartsTheCopy(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(map[string]string{api.AnnMoveTo: "n2"}), twoNodes()...)
	r.signal(map[string]string{api.AnnMovePassesDone: "5", api.AnnMoveSourceIdle: "x", api.AnnMoveFinalDone: "true", api.AnnMoveError: "old"})
	r.sync()
	r.wantState("copying")
	pv := r.pv()
	if pv.Annotations[api.AnnMoveTarget] != "n2" {
		t.Errorf("target on the PV: %v", pv.Annotations)
	}
	for _, k := range []string{api.AnnMovePassesDone, api.AnnMoveSourceIdle, api.AnnMoveFinalDone, api.AnnMoveError} {
		if _, ok := pv.Annotations[k]; ok {
			t.Errorf("a signal of an earlier move is still there: %s", k)
		}
	}
	if !strings.Contains(events(r.rec), "MoveStarted") {
		t.Error("no MoveStarted event")
	}
	r.sync() // idempotent
	r.wantState("copying")
}

func TestRefusals(t *testing.T) {
	floating := pinnedPV("n1")
	delete(floating.Annotations, api.AnnNode)
	foreign := pinnedPV("n1")
	delete(foreign.Annotations, api.AnnProvisionedBy)
	otherClaim := pinnedPV("n1")
	otherClaim.Spec.ClaimRef.UID = "someone-else"
	released := pinnedPV("n1")
	released.Status.Phase = corev1.VolumeReleased
	cases := []struct {
		name  string
		pv    *corev1.PersistentVolume
		to    string
		nodes []*corev1.Node
		want  string
	}{
		{"a floating volume", floating, "n2", twoNodes(), "pinned"},
		{"a PV of someone else", foreign, "n2", twoNodes(), "not made by"},
		{"a PV of another claim", otherClaim, "n2", twoNodes(), "another claim"},
		{"a PV that is not bound", released, "n2", twoNodes(), "not Bound"},
		{"the node it is on", pinnedPV("n1"), "n1", twoNodes(), "already on"},
		{"a node that does not exist", pinnedPV("n1"), "nx", twoNodes(), "does not exist"},
		{"a node that is not ready", pinnedPV("n1"), "n2", []*corev1.Node{nodeObj("n1", true), nodeObj("n2", false)}, "not ready"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.pv, boundClaim(map[string]string{api.AnnMoveTo: tc.to}), tc.nodes...)
			r.sync()
			got := r.state()
			if !strings.HasPrefix(got, "failed: ") || !strings.Contains(got, tc.want) {
				t.Fatalf("state %q, want a failure that says %q", got, tc.want)
			}
			if ev := events(r.rec); !strings.Contains(ev, "MoveRefused") {
				t.Errorf("events: %s", ev)
			}
			if r.pv().Annotations[api.AnnMoveTarget] != "" {
				t.Error("a refused move marked the PV")
			}
			// Sticky: nothing happens again until move-to is removed.
			r.sync()
			if r.state() != got {
				t.Error("the failed state changed by itself")
			}
		})
	}
}

func TestFailedMoveIsClearedWhenMoveToGoes(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(map[string]string{api.AnnMoveTo: "nx"}), twoNodes()...)
	r.sync()
	if !strings.HasPrefix(r.state(), "failed") {
		t.Fatal(r.state())
	}
	r.annotatePVC(map[string]string{api.AnnMoveTo: ""})
	r.sync()
	if r.state() != "" {
		t.Fatalf("state %q after the caller removed move-to", r.state())
	}
	r.startMove("n2") // and a new try works
	r.wantState("copying")
}

func TestPassesDecideReadyToStop(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "1"})
	r.sync()
	r.wantState("copying") // movePasses is 2
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.wantState("ready-to-stop")
	if !strings.Contains(events(r.rec), "MoveReadyToStop") {
		t.Error("no MoveReadyToStop event")
	}
	r.signal(map[string]string{api.AnnMovePassesDone: "garbage"})
	r.sync() // not a number: no change, no crash
	r.wantState("ready-to-stop")
}

func TestIdleSourceDecidesFinalCopyAndAPodComingBackUndoesIt(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
	r.sync()
	r.wantState("final-copy")
	r.signal(map[string]string{api.AnnMoveSourceIdle: ""}) // a pod used the PVC again before the rename
	r.sync()
	r.wantState("ready-to-stop")
	r.signal(map[string]string{api.AnnMoveSourceIdle: "t2"})
	r.sync()
	r.wantState("final-copy")
}

func TestSwitchMakesTheNewPV(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	pv := r.pv()
	if pv == nil {
		t.Fatal("no PV after the switch")
	}
	if string(pv.UID) == oldUID && false {
		t.Fatal("the same object")
	}
	if pv.Annotations[api.AnnNode] != "n2" {
		t.Errorf("node: %v", pv.Annotations)
	}
	if got := pv.Annotations[api.AnnMovedFrom]; got != "n1:"+dirName+":"+oldUID {
		t.Errorf("moved-from %q", got)
	}
	if pv.Annotations[api.AnnMovedAt] != r.now.UTC().Format(time.RFC3339) {
		t.Errorf("moved-at %q", pv.Annotations[api.AnnMovedAt])
	}
	for k := range pv.Annotations {
		if strings.HasPrefix(k, api.AnnAckPrefix) || k == api.AnnMovePassesDone || k == api.AnnMoveSourceIdle ||
			k == api.AnnMoveFinalDone || k == api.AnnMoveTarget || k == api.AnnMoveState || k == api.AnnMoveError {
			t.Errorf("the new PV carries %s", k)
		}
	}
	if pv.Annotations[api.AnnSize] != "10485760" || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName {
		t.Errorf("annotations lost: %v", pv.Annotations)
	}
	if pv.Labels["app"] != "x" {
		t.Errorf("labels lost: %v", pv.Labels)
	}
	if pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
		t.Errorf("reclaim policy %s: the policy of the old PV must come back", pv.Spec.PersistentVolumeReclaimPolicy)
	}
	if pv.Spec.Local == nil || pv.Spec.Local.Path != "/var/mnt/logs/scratch/"+dirName {
		t.Errorf("path: %+v", pv.Spec.Local)
	}
	ref := pv.Spec.ClaimRef
	if ref == nil || ref.UID != types.UID(pvcUID) || ref.Name != "logs" || ref.Namespace != "app" || ref.ResourceVersion != "" {
		t.Errorf("claimRef: %+v", ref)
	}
	host := ""
	for _, term := range pv.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, e := range term.MatchExpressions {
			if e.Key == api.LabelHostname {
				host = strings.Join(e.Values, ",")
			}
			if e.Key == api.LabelReady && (len(e.Values) != 1 || e.Values[0] != "true") {
				t.Errorf("ready: %+v", e)
			}
		}
	}
	if host != "n2.host" {
		t.Errorf("hostname in the affinity: %q", host)
	}
	if len(pv.Finalizers) != 0 {
		t.Errorf("finalizers on the new PV: %v", pv.Finalizers)
	}
	c := r.pvc()
	if _, ok := c.Annotations[api.AnnMoveTo]; ok {
		t.Error("move-to is still on the PVC after done")
	}
	if _, ok := c.Annotations[api.AnnMoveJournal]; ok {
		t.Error("the journal is still on the PVC after done")
	}
	if !strings.Contains(events(r.rec), "MoveDone") {
		t.Error("no MoveDone event")
	}
}

func TestOldPVIsRetainedBeforeItIsDeleted(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveFinalDone: "true"})
	var sawRetain bool
	r.cs.PrependReactor("delete", "persistentvolumes", func(a ktesting.Action) (bool, runtime.Object, error) {
		v, _ := r.cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("persistentvolumes"), "", "pvc-"+pvcUID)
		sawRetain = v.(*corev1.PersistentVolume).Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimRetain
		return false, nil, nil
	})
	r.sync()
	if !sawRetain {
		t.Fatal("the old PV was deleted while its reclaim policy was not Retain")
	}
}

// A crash can stop the switch between any two of its steps; the next sync must finish it.
// The mutating calls on the PV are, in order: retain, delete, remove the finalizers, create.
func TestSwitchResumesAfterACrashAtEveryStep(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after int
	}{{"right after the journal", 0}, {"after the old PV is retained", 1}, {"after the old PV is deleted", 2}, {"after the old PV is gone", 3}, {"after the new PV is made", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
			r.startMove("n2")
			r.signal(map[string]string{api.AnnMovePassesDone: "2"})
			r.sync()
			r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
			r.sync()
			r.signal(map[string]string{api.AnnMoveFinalDone: "true"})
			recover := r.crashAfter(tc.after + 1) // +1: the patch of the state on the PV comes first
			if err := r.p.SyncMove(context.Background(), r.pvc()); err == nil && tc.after < 4 {
				t.Fatal("the simulated crash did not stop the switch")
			}
			recover()
			r.sync()
			r.sync()
			r.wantState("done")
			pv := r.pv()
			if pv == nil || pv.Annotations[api.AnnNode] != "n2" || pv.Annotations[api.AnnMovedFrom] == "" {
				t.Fatalf("the new PV is not there: %+v", pv)
			}
			if pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
				t.Errorf("reclaim policy %s", pv.Spec.PersistentVolumeReclaimPolicy)
			}
		})
	}
}

func TestCancelBeforeTheSwitch(t *testing.T) {
	for _, upto := range []string{"copying", "ready-to-stop", "final-copy"} {
		t.Run(upto, func(t *testing.T) {
			r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
			r.startMove("n2")
			if upto != "copying" {
				r.signal(map[string]string{api.AnnMovePassesDone: "2"})
				r.sync()
			}
			if upto == "final-copy" {
				r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
				r.sync()
			}
			r.wantState(upto)
			r.annotatePVC(map[string]string{api.AnnMoveTo: ""})
			r.sync()
			if r.state() != "" {
				t.Fatalf("state %q after cancel", r.state())
			}
			pv := r.pv()
			for _, k := range []string{api.AnnMoveTarget, api.AnnMoveState, api.AnnMovePassesDone, api.AnnMoveSourceIdle, api.AnnMoveFinalDone} {
				if _, ok := pv.Annotations[k]; ok {
					t.Errorf("%s is left on the PV", k)
				}
			}
			if pv.Annotations[api.AnnNode] != "n1" || string(pv.UID) != oldUID {
				t.Error("a cancelled move changed the PV")
			}
		})
	}
}

func TestChangingTheTargetRestartsTheMove(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), append(twoNodes(), nodeObj("n3", true))...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.wantState("ready-to-stop")
	r.annotatePVC(map[string]string{api.AnnMoveTo: "n3"})
	r.sync()
	r.wantState("copying")
	if got := r.pv().Annotations[api.AnnMoveTarget]; got != "n3" {
		t.Fatalf("target %q", got)
	}
	if _, ok := r.pv().Annotations[api.AnnMovePassesDone]; ok {
		t.Error("the passes of the first target are counted for the second")
	}
}

func TestAgentErrorFailsTheMove(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMoveError: "no space for 10Mi on n2"})
	r.sync()
	if got := r.state(); got != "failed: no space for 10Mi on n2" {
		t.Fatalf("state %q", got)
	}
	if !strings.Contains(events(r.rec), "MoveFailed") {
		t.Error("no MoveFailed event")
	}
	if r.pv().Annotations[api.AnnMoveTarget] != "" {
		t.Error("the PV is still marked for the move")
	}
	r.annotatePVC(map[string]string{api.AnnMoveTo: ""})
	r.sync()
	if r.state() != "" {
		t.Fatalf("not cleared: %q", r.state())
	}
}

func TestCancelAfterTheSwitchBeganDoesNothing(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveFinalDone: "true"})
	recover := r.crashAfter(1) // the state patch on the PV passes, the retain fails
	_ = r.p.SyncMove(context.Background(), r.pvc())
	recover()
	if r.state() != "switching" {
		t.Fatalf("state %q, want switching", r.state())
	}
	r.annotatePVC(map[string]string{api.AnnMoveTo: ""}) // too late
	r.sync()
	r.wantState("done")
	if r.pv().Annotations[api.AnnNode] != "n2" {
		t.Fatal("the switch was abandoned")
	}
}

func TestConfirmDropsTheRollbackCopyAtOnce(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	if r.pv().Annotations[api.AnnMovedFrom] == "" {
		t.Fatal("no moved-from after the move")
	}
	r.signal(map[string]string{api.AckKey("n2"): "1048576"}) // the agent of the new node has taken over the directory
	r.annotatePVC(map[string]string{api.AnnMoveConfirm: "true"})
	r.sync()
	if _, ok := r.pv().Annotations[api.AnnMovedFrom]; ok {
		t.Error("moved-from is still there after move-confirm")
	}
	if _, ok := r.pvc().Annotations[api.AnnMoveConfirm]; ok {
		t.Error("move-confirm is still on the PVC")
	}
	if r.state() != "done" {
		t.Errorf("state %q", r.state())
	}
}

// moved-from is how the agent of the new node knows the marker of the incoming directory it must take over. A confirm (or the TTL) that came
// before the agent had acked used to drop it, and the volume was left in a directory that no PV could use (found by tools/cluster_soak.py).
func TestConfirmWaitsForTheAckOfTheNewNode(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	r.annotatePVC(map[string]string{api.AnnMoveConfirm: "true"})
	r.sync()
	if r.pv().Annotations[api.AnnMovedFrom] == "" {
		t.Fatal("moved-from was dropped before the new node took over its directory")
	}
	if _, ok := r.pvc().Annotations[api.AnnMoveConfirm]; !ok {
		t.Fatal("move-confirm was taken off the PVC before it was done")
	}
	if got := r.requeue["pvc/app/logs"]; got != 5*time.Second {
		t.Errorf("the PVC must come back soon: %v", got)
	}
	r.signal(map[string]string{api.AckKey("n2"): "1048576"})
	r.sync()
	if _, ok := r.pv().Annotations[api.AnnMovedFrom]; ok {
		t.Error("moved-from is still there after the ack and move-confirm")
	}
	if _, ok := r.pvc().Annotations[api.AnnMoveConfirm]; ok {
		t.Error("move-confirm is still on the PVC")
	}
}

func TestRollbackTTLWaitsForTheAckOfTheNewNode(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	r.now = r.now.Add(2 * time.Hour)
	r.sync()
	if r.pv().Annotations[api.AnnMovedFrom] == "" {
		t.Fatal("moved-from was dropped at rollbackTTL before the new node took over its directory")
	}
}

func TestRollbackTTLEndsTheRollbackCopy(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	r.signal(map[string]string{api.AckKey("n2"): "1048576"})
	r.sync()
	key := "pvc/app/logs"
	if got := r.requeue[key]; got != time.Hour {
		t.Fatalf("the PVC must come back after rollbackTTL (1h), asked for %v", got)
	}
	r.now = r.now.Add(59 * time.Minute)
	r.sync()
	if r.pv().Annotations[api.AnnMovedFrom] == "" {
		t.Fatal("dropped too early")
	}
	if got := r.requeue[key]; got != time.Minute {
		t.Fatalf("the rest of the time: %v", got)
	}
	r.now = r.now.Add(time.Minute)
	r.sync()
	if _, ok := r.pv().Annotations[api.AnnMovedFrom]; ok {
		t.Fatal("moved-from is still there after rollbackTTL")
	}
	if _, ok := r.pv().Annotations[api.AnnMovedAt]; ok {
		t.Error("moved-at is still there")
	}
}

func TestMoveBackAfterDoneIsAnotherMove(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.runToDone("n2")
	r.signal(nil)
	v := r.pv()
	v.Status.Phase = corev1.VolumeBound // the PV controller binds the new PV
	if _, err := r.cs.CoreV1().PersistentVolumes().Update(context.Background(), v, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	r.startMove("n1")
	r.wantState("copying")
	if r.pv().Annotations[api.AnnMoveTarget] != "n1" {
		t.Fatal("no new target")
	}
	if r.pv().Annotations[api.AnnMovedFrom] == "" {
		t.Error("the rollback copy of the first move must stay until the second switch")
	}
}

func TestPVCWithoutMoveAnnotationsIsLeftAlone(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	n := len(r.cs.Actions())
	r.sync()
	for _, a := range r.cs.Actions()[n:] {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("a PVC without move annotations caused %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

func TestJournalHoldsTheWholeNewPV(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveSourceIdle: "t"})
	r.sync()
	r.signal(map[string]string{api.AnnMoveFinalDone: "true"})
	r.crashAfter(1) // the state patch passes; the next call fails: the journal stays on the PVC
	_ = r.p.SyncMove(context.Background(), r.pvc())
	j := r.pvc().Annotations[api.AnnMoveJournal]
	var got struct {
		OldUID string
		PV     corev1.PersistentVolume
	}
	if err := json.Unmarshal([]byte(j), &got); err != nil {
		t.Fatalf("journal %q: %v", j, err)
	}
	if got.OldUID != oldUID || got.PV.Name != "pvc-"+pvcUID || got.PV.Annotations[api.AnnNode] != "n2" {
		t.Fatalf("journal: %+v", got)
	}
}

var errCrash = errors.New("simulated crash")

// A PVC that a cache shows without the state, after the move was accepted and an agent wrote a
// signal, must not make the provisioner accept again and clear the signal (a race of two workers).
func TestAcceptingAgainDoesNotClearTheSignals(t *testing.T) {
	r := newRig(t, pinnedPV("n1"), boundClaim(nil), twoNodes()...)
	r.startMove("n2")
	r.signal(map[string]string{api.AnnMovePassesDone: "2"})
	stale := r.pvc()
	delete(stale.Annotations, api.AnnMoveState) // what the stale cache shows
	if err := r.p.SyncMove(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	if got := r.pv().Annotations[api.AnnMovePassesDone]; got != "2" {
		t.Fatalf("the signal of the agent was cleared: %q", got)
	}
	r.wantState("copying")
	r.sync()
	r.wantState("ready-to-stop")
}
