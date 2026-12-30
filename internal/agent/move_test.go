package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/door"
)

// The agent of the test is on n1. A volume that lives on n2 is moved to it.
const incomingDir = "mv"

func movingPV(state string) *corev1.PersistentVolume {
	pv := pvOf(incomingDir, incomingDir, "1048576")
	pv.Annotations[api.AnnNode] = "n2"
	pv.Annotations[api.AnnMoveTarget] = "n1"
	if state != "" {
		pv.Annotations[api.AnnMoveState] = state
	}
	return pv
}

func TestIncomingDirectoryIsMadeForAMoveToThisNode(t *testing.T) {
	pv := movingPV("copying")
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	if fv.dirs[incomingDir] != 1048576 || fv.owner[incomingDir] != "incoming:uid-"+incomingDir {
		t.Fatalf("directory: %v, marker %q", fv.dirs, fv.owner[incomingDir])
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
	if got.Annotations[api.AnnMoveIncoming] != "n1" {
		t.Errorf("the PV does not say that the incoming directory is ready: %v", got.Annotations)
	}
	if got.Annotations[api.AckKey("n1")] != "" {
		t.Error("an ack was written for a PV that is not on this node")
	}
	for _, st := range []string{"ready-to-stop", "final-copy"} {
		pv2 := movingPV(st)
		a, fv, _, _ := setup(pv2, pvcOf(incomingDir, "1048576"))
		a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv2})
		if _, ok := fv.dirs[incomingDir]; !ok {
			t.Errorf("no directory in state %s", st)
		}
	}
}

func TestNoIncomingDirectoryWhenTheMoveIsNotForThisNode(t *testing.T) {
	wrongTarget := movingPV("copying")
	wrongTarget.Annotations[api.AnnMoveTarget] = "n3"
	cases := map[string]*corev1.PersistentVolume{
		"no state":        movingPV(""),
		"switching":       movingPV("switching"),
		"done":            movingPV("done"),
		"failed":          movingPV("failed: x"),
		"another target":  wrongTarget,
		"already on here": func() *corev1.PersistentVolume { p := movingPV("copying"); p.Annotations[api.AnnNode] = "n1"; return p }(),
	}
	for name, pv := range cases {
		t.Run(name, func(t *testing.T) {
			a, fv, _, _ := setup(pv, pvcOf(incomingDir, ""))
			a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
			if name == "already on here" {
				return // it is an ordinary volume of this node then
			}
			if _, ok := fv.dirs[incomingDir]; ok {
				t.Fatal("a directory was made")
			}
		})
	}
}

func TestNoRoomFailsTheMoveOnce(t *testing.T) {
	pv := movingPV("copying")
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "10485760"))
	a.FSFree = func() uint64 { return 1 << 20 }
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) == 0 {
		t.Fatal("no error")
	}
	if _, ok := fv.dirs[incomingDir]; ok {
		t.Fatal("a directory was made without room")
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
	msg := got.Annotations[api.AnnMoveError]
	if !strings.Contains(msg, "not enough free space") || !strings.HasPrefix(msg, "node n1: ") {
		t.Fatalf("move-error %q", msg)
	}
	// The same failure is written once.
	patches := 0
	for _, act := range cs.Actions() {
		if act.GetVerb() == "patch" {
			patches++
		}
	}
	a.SyncAll(context.Background(), []*corev1.PersistentVolume{got})
	n := 0
	for _, act := range cs.Actions() {
		if act.GetVerb() == "patch" {
			n++
		}
	}
	if n != patches {
		t.Errorf("the same move-error was written again (%d patches, then %d)", patches, n)
	}
}

func TestIncomingDirectoryOfAnotherPVFailsTheMove(t *testing.T) {
	pv := movingPV("copying")
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	fv.dirs[incomingDir], fv.owner[incomingDir] = 1, "uid-someone-else"
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) == 0 {
		t.Fatal("no error")
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
	if !strings.Contains(got.Annotations[api.AnnMoveError], "belongs to PV") {
		t.Fatalf("move-error %q", got.Annotations[api.AnnMoveError])
	}
	if fv.owner[incomingDir] != "uid-someone-else" {
		t.Error("the directory of another PV was changed")
	}
}

func TestIncomingDirectoryIsKeptWhileTheMoveRunsAndGoesWhenItIsCancelled(t *testing.T) {
	pv := movingPV("copying")
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	ctx := context.Background()
	list := []*corev1.PersistentVolume{pv}
	a.SyncAll(ctx, list)
	ck.t = ck.t.Add(48 * time.Hour)
	res := a.SyncAll(ctx, list)
	if len(fv.removed) != 0 || res.Stats.Orphans != 0 {
		t.Fatalf("the incoming directory was treated as an orphan: removed %v, orphans %d", fv.removed, res.Stats.Orphans)
	}
	// The caller cancels: the provisioner takes the move off the PV.
	cancelled := pv.DeepCopy()
	delete(cancelled.Annotations, api.AnnMoveTarget)
	delete(cancelled.Annotations, api.AnnMoveState)
	if _, err := cs.CoreV1().PersistentVolumes().Update(ctx, cancelled, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	list = []*corev1.PersistentVolume{cancelled}
	res = a.SyncAll(ctx, list)
	if len(fv.removed) != 0 || res.Stats.Orphans != 1 {
		t.Fatalf("after the cancel the directory waits for orphanTTL: removed %v, orphans %d", fv.removed, res.Stats.Orphans)
	}
	ck.t = ck.t.Add(11 * time.Minute)
	a.SyncAll(ctx, list)
	if len(fv.removed) != 1 {
		t.Fatalf("not removed after orphanTTL: %v", fv.removed)
	}
}

func TestStaleCacheCannotRemoveAnIncomingDirectory(t *testing.T) {
	pv := movingPV("copying")
	a, fv, _, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs[incomingDir], fv.owner[incomingDir] = 1, "incoming:uid-"+incomingDir
	ctx := context.Background()
	a.SyncAll(ctx, nil) // a cache that is behind: no PVs
	ck.t = ck.t.Add(time.Hour)
	res := a.SyncAll(ctx, nil)
	if len(fv.removed) != 0 {
		t.Fatalf("removed %v against the API server", fv.removed)
	}
	if len(res.Errors) == 0 {
		t.Error("the refusal must be reported")
	}
}

func TestNewPVAdoptsTheIncomingDirectory(t *testing.T) {
	// The move is switched: the new PV (new UID) is on this node and names the old one in moved-from.
	nv := pvOf(incomingDir, incomingDir, "1048576")
	nv.UID = types.UID("uid-new")
	nv.Annotations[api.AnnNode] = "n1"
	nv.Annotations[api.AnnMovedFrom] = "n2:" + incomingDir + ":uid-old"
	a, fv, cs, _ := setup(nv, pvcOf(incomingDir, "1048576"))
	fv.dirs[incomingDir], fv.owner[incomingDir] = 1048576, "incoming:uid-old"
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{nv})
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	if fv.owner[incomingDir] != "uid-new" {
		t.Fatalf("marker %q: the directory was not adopted", fv.owner[incomingDir])
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), nv.Name, metav1.GetOptions{})
	if got.Annotations[api.AckKey("n1")] == "" {
		t.Error("the new PV was not acknowledged")
	}
	if len(fv.removed) != 0 {
		t.Error("the adopted directory was removed")
	}
}

func TestAuthorizeMove(t *testing.T) {
	ready := movingPV("final-copy")
	ready.Annotations[api.AnnMoveIncoming] = "n1"
	notReady := movingPV("copying")
	req := door.Request{Identity: door.Identity{Node: "n2", ServiceAccount: "xfsp/agent"}, Volume: ready.Name}
	cases := []struct {
		name string
		pv   *corev1.PersistentVolume
		sa   string
		mut  func(*door.Request)
		want string // "" means allowed
	}{
		{"allowed", ready, "xfsp/agent", nil, ""},
		{"another ServiceAccount", ready, "xfsp/other", nil, "ServiceAccount"},
		{"no ServiceAccount configured", ready, "", nil, "ServiceAccount"},
		{"a sender on another node", ready, "xfsp/agent", func(r *door.Request) { r.Node = "n3" }, "sender is on node"},
		{"an unknown volume", ready, "xfsp/agent", func(r *door.Request) { r.Volume = "nope" }, "volume nope"},
		{"no volume", ready, "xfsp/agent", func(r *door.Request) { r.Volume = "" }, "no volume"},
		{"a volume with a slash", ready, "xfsp/agent", func(r *door.Request) { r.Volume = "a/b" }, "no volume"},
		{"the incoming directory is not ready", notReady, "xfsp/agent", func(r *door.Request) { r.Volume = notReady.Name }, "not ready"},
		{"a volume that is not moving", pvOf("plain", "plain", "1"), "xfsp/agent", func(r *door.Request) { r.Volume = "pv-plain" }, "not being moved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _, _ := setup(tc.pv)
			a.DoorSA = tc.sa
			r := req
			if tc.mut != nil {
				tc.mut(&r)
			}
			sess, err := a.AuthorizeMove(context.Background(), r)
			if tc.want == "" {
				if err != nil || sess.Path != base+"/"+incomingDir {
					t.Fatalf("session %+v, error %v", sess, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want one that says %q", err, tc.want)
			}
		})
	}
}

// A move that was cancelled leaves its incoming directory, marked with the UID of the PV of that time. A move
// to another node replaces the PV, so a later move to this node finds a directory of a PV that is gone: the
// agent makes it again, it does not fail the move until orphanTTL (found by tools/cluster_soak.py).
func TestStaleIncomingDirectoryOfACancelledMoveIsMadeAgain(t *testing.T) {
	pv := movingPV("copying")
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	fv.dirs[incomingDir], fv.owner[incomingDir] = 1, "incoming:uid-of-the-pv-before-an-earlier-move"
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	if fv.owner[incomingDir] != "incoming:uid-"+incomingDir || fv.dirs[incomingDir] != 1048576 {
		t.Fatalf("the directory was not made again: %v, marker %q", fv.dirs, fv.owner[incomingDir])
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
	if got.Annotations[api.AnnMoveError] != "" || got.Annotations[api.AnnMoveIncoming] != "n1" {
		t.Errorf("annotations: %v", got.Annotations)
	}
}

// A PV of another class, with another base path (another installation in the same cluster), is
// none of this agent's business: no directory, no error, nothing written on the PV. It was found on
// 2026-12-28, when the agents of the installed release failed the moves of the end-to-end test.
func TestAMoveOfAnotherClassIsLeftAlone(t *testing.T) {
	pv := movingPV("copying")
	pv.Spec.StorageClassName = "another-class"
	pv.Spec.Local.Path = "/other/base/" + incomingDir
	a, fv, cs, _ := setup(pv, pvcOf(incomingDir, "1048576"))
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) != 0 {
		t.Fatalf("errors for a PV of another class: %v", res.Errors)
	}
	if len(fv.dirs) != 0 {
		t.Fatalf("a directory was made: %v", fv.dirs)
	}
	got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
	if got.Annotations[api.AnnMoveError] != "" || got.Annotations[api.AnnMoveIncoming] != "" {
		t.Errorf("the PV of another class was written to: %v", got.Annotations)
	}
}

// Another installation of the add-on in the same cluster has its own class and base path. Whatever
// state its volumes are in, this agent does not touch them: no error, no directory, no write on the PV,
// no copy it would keep. The cases are the states that the agent has code for (a plain volume, the
// target and the source of a move, a rollback copy, a released volume).
func TestVolumesOfAnotherClassAreLeftAloneInEveryState(t *testing.T) {
	other := func(mod func(pv *corev1.PersistentVolume)) *corev1.PersistentVolume {
		pv := pvOf("x", "x", "1048576")
		pv.Spec.StorageClassName = "another-class"
		pv.Spec.Local.Path = "/other/base/x"
		pv.Annotations[api.AnnNode] = "n1"
		mod(pv)
		return pv
	}
	cases := map[string]*corev1.PersistentVolume{
		"pinned to this node": other(func(*corev1.PersistentVolume) {}),
		"floating":            other(func(pv *corev1.PersistentVolume) { delete(pv.Annotations, api.AnnNode) }),
		"target of a move": other(func(pv *corev1.PersistentVolume) {
			pv.Annotations[api.AnnNode], pv.Annotations[api.AnnMoveTarget], pv.Annotations[api.AnnMoveState] = "n2", "n1", "copying"
		}),
		"source of a move": other(func(pv *corev1.PersistentVolume) {
			pv.Annotations[api.AnnMoveTarget], pv.Annotations[api.AnnMoveState] = "n2", "final-copy"
		}),
		"rollback copy on this node": other(func(pv *corev1.PersistentVolume) {
			pv.Annotations[api.AnnNode] = "n2"
			pv.Annotations[api.AnnMovedFrom] = "n1:x:old-uid"
		}),
		"released": other(func(pv *corev1.PersistentVolume) { pv.Status.Phase = corev1.VolumeReleased }),
	}
	for name, pv := range cases {
		t.Run(name, func(t *testing.T) {
			before := map[string]string{}
			for k, v := range pv.Annotations {
				before[k] = v
			}
			a, fv, cs, rec := setup(pv, pvcOf("x", "1048576"))
			res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
			if len(res.Errors) != 0 {
				t.Errorf("errors: %v", res.Errors)
			}
			if len(fv.dirs) != 0 {
				t.Errorf("a directory was made: %v", fv.dirs)
			}
			if len(rec.Events) != 0 {
				t.Errorf("an event was sent: %s", <-rec.Events)
			}
			got, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv.Name, metav1.GetOptions{})
			if len(got.Annotations) != len(before) {
				t.Errorf("annotations changed: %v, was %v", got.Annotations, before)
			}
			for k, v := range before {
				if got.Annotations[k] != v {
					t.Errorf("annotation %s changed: %q, was %q", k, got.Annotations[k], v)
				}
			}
			if kept := a.rollbackCopies([]*corev1.PersistentVolume{pv}); len(kept) != 0 {
				t.Errorf("a copy of another class is kept: %v", kept)
			}
		})
	}
}
