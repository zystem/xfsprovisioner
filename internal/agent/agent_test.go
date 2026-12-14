package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
	"github.com/zystem/xfsprovisioner/internal/volume"
	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

// fakeVolumes records what the agent asks for.
type fakeVolumes struct {
	dirs   map[string]uint64 // name -> limit
	owner  map[string]string // name -> marker; "" means a foreign directory
	scans  int
	failOn string

	removed []string
	pruned  map[string]time.Time // name -> cutoff of the last call
	usage   xfsquota.Usage
}

func (f *fakeVolumes) Scan() ([]volume.Info, error) {
	f.scans++
	var out []volume.Info
	for n := range f.dirs {
		out = append(out, volume.Info{Name: n, PVUID: f.owner[n], Project: volume.ProjectMin + 1, Inherit: true})
	}
	return out, nil
}
func (f *fakeVolumes) UsageByProject(uint32) (xfsquota.Usage, error) { return f.usage, nil }
func (f *fakeVolumes) Rename(from, to string) error {
	v, ok := f.dirs[from]
	if !ok {
		return fmt.Errorf("no directory %s", from)
	}
	if _, taken := f.dirs[to]; taken {
		return fmt.Errorf("directory %s exists", to)
	}
	f.dirs[to], f.owner[to] = v, f.owner[from]
	delete(f.dirs, from)
	delete(f.owner, from)
	return nil
}

func (f *fakeVolumes) Remove(name, uid string) error {
	f.removed = append(f.removed, name)
	delete(f.dirs, name)
	return nil
}
func (f *fakeVolumes) PruneOlder(name string, cutoff time.Time) (int, error) {
	f.pruned[name] = cutoff
	return 2, nil
}
func (f *fakeVolumes) Applied(name string) (uint64, bool, error) {
	v, ok := f.dirs[name]
	return v, ok, nil
}
func (f *fakeVolumes) EnsureWith(infos []volume.Info, sp volume.Spec) (volume.Result, []volume.Info, error) {
	if sp.Name == f.failOn {
		return volume.Result{}, infos, errors.New("disk on fire")
	}
	_, existed := f.dirs[sp.Name]
	if cur := f.owner[sp.Name]; existed && cur != sp.PVUID && (sp.AdoptFrom == "" || cur != sp.AdoptFrom) {
		return volume.Result{}, infos, fmt.Errorf("directory %s belongs to PV %q, not %q", sp.Name, cur, sp.PVUID)
	}
	changed := f.dirs[sp.Name] != sp.Size
	f.dirs[sp.Name] = sp.Size
	f.owner[sp.Name] = sp.PVUID
	out := []volume.Info{}
	for _, i := range infos {
		if i.Name != sp.Name {
			out = append(out, i)
		}
	}
	out = append(out, volume.Info{Name: sp.Name, PVUID: sp.PVUID, Project: volume.ProjectMin + 1, Inherit: true})
	return volume.Result{Created: !existed, LimitChanged: changed}, out, nil
}

const base = "/var/mnt/logs/scratch"

func pvOf(name, uid string, size string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-" + name, UID: types.UID("uid-" + name),
			Annotations: map[string]string{api.AnnProvisionedBy: api.ProvisionerName, api.AnnSize: size}},
		Spec: corev1.PersistentVolumeSpec{
			StorageClassName:       "node-scratch",
			Capacity:               corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			PersistentVolumeSource: corev1.PersistentVolumeSource{Local: &corev1.LocalVolumeSource{Path: base + "/" + name}},
			ClaimRef:               &corev1.ObjectReference{Namespace: "app", Name: "pvc-" + name, UID: types.UID("pvcuid-" + name)},
		},
	}
}

func pvcOf(name, ann string) *corev1.PersistentVolumeClaim {
	c := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "pvc-" + name, UID: types.UID("pvcuid-" + name)}}
	if ann != "" {
		c.Annotations = map[string]string{api.AnnSize: ann}
	}
	return c
}

func setup(objs ...any) (*Agent, *fakeVolumes, *fake.Clientset, *record.FakeRecorder) {
	var ro []runtime.Object
	for _, o := range objs {
		ro = append(ro, o.(runtime.Object))
	}
	cs := fake.NewClientset(ro...)
	fv := &fakeVolumes{dirs: map[string]uint64{}, owner: map[string]string{}, pruned: map[string]time.Time{}}
	rec := record.NewFakeRecorder(50)
	a := &Agent{Node: "n1", ClassName: "node-scratch", Params: class.Params{BasePath: base, Mode: 0o770, MaxVolumePercent: 50},
		Client: cs, Volumes: fv, Events: rec, FSSize: func() uint64 { return 10 << 30 }}
	return a, fv, cs, rec
}

func ackOf(t *testing.T, cs *fake.Clientset, pv string) string {
	t.Helper()
	got, err := cs.CoreV1().PersistentVolumes().Get(context.Background(), pv, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return got.Annotations[api.AckKey("n1")]
}

func TestCreateFromPVCAnnotationAndAck(t *testing.T) {
	pv := pvOf("a", "a", "1048576")
	a, fv, cs, _ := setup(pv, pvcOf("a", "5Mi"))
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) != 0 || res.Applied != 1 {
		t.Fatalf("%+v", res)
	}
	if fv.dirs["a"] != 5<<20 {
		t.Errorf("limit %d, want the PVC annotation 5Mi", fv.dirs["a"])
	}
	if got := ackOf(t, cs, "pv-a"); got != strconv.Itoa(5<<20) {
		t.Errorf("ack %q", got)
	}
	if fv.scans != 1 {
		t.Errorf("%d scans", fv.scans)
	}
}

func TestPVAnnotationIsUsedWhenPVCHasNone(t *testing.T) {
	pv := pvOf("b", "b", "2097152")
	a, fv, _, _ := setup(pv, pvcOf("b", ""))
	a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if fv.dirs["b"] != 2<<20 {
		t.Errorf("limit %d", fv.dirs["b"])
	}
}

func TestBadAnnotationKeepsTheLimit(t *testing.T) {
	pv := pvOf("c", "c", "1048576")
	pvc := pvcOf("c", "3Mi")
	a, fv, _, rec := setup(pv, pvc)
	a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if fv.dirs["c"] != 3<<20 {
		t.Fatalf("setup: %d", fv.dirs["c"])
	}
	for _, bad := range []string{"junk", "0", "-5Mi", "100Gi"} { // 100Gi is above 50% of 10Gi
		pvc.Annotations[api.AnnSize] = bad
		if _, err := a.Client.CoreV1().PersistentVolumeClaims("app").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
		if len(res.Errors) != 0 {
			t.Errorf("%q: %v", bad, res.Errors)
		}
		if fv.dirs["c"] != 3<<20 {
			t.Errorf("%q changed the limit to %d", bad, fv.dirs["c"])
		}
	}
	if len(rec.Events) == 0 {
		t.Error("no SizeRefused event")
	}
}

func TestResizeFollowsAnnotationUpAndDown(t *testing.T) {
	pv := pvOf("d", "d", "1048576")
	pvc := pvcOf("d", "4Mi")
	a, fv, _, _ := setup(pv, pvc)
	for _, s := range []struct {
		ann  string
		want uint64
	}{{"4Mi", 4 << 20}, {"8Mi", 8 << 20}, {"2Mi", 2 << 20}} {
		pvc.Annotations[api.AnnSize] = s.ann
		if _, err := a.Client.CoreV1().PersistentVolumeClaims("app").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
		if fv.dirs["d"] != s.want {
			t.Errorf("annotation %s: limit %d, want %d", s.ann, fv.dirs["d"], s.want)
		}
	}
}

func TestOnePVFailsOthersContinue(t *testing.T) {
	p1, p2 := pvOf("e", "e", "1048576"), pvOf("f", "f", "1048576")
	a, fv, _, rec := setup(p1, p2, pvcOf("e", ""), pvcOf("f", ""))
	fv.failOn = "e"
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{p1, p2})
	if len(res.Errors) != 1 || res.Applied != 1 {
		t.Fatalf("%+v", res)
	}
	if _, ok := fv.dirs["f"]; !ok {
		t.Error("the second PV was not made")
	}
	if len(rec.Events) == 0 {
		t.Error("no event for the failed PV")
	}
}

func TestMineFilters(t *testing.T) {
	a, _, _, _ := setup()
	ok := pvOf("g", "g", "1")
	if !a.Mine(ok) {
		t.Fatal("own PV not mine")
	}
	cases := map[string]func(*corev1.PersistentVolume){
		"other class":      func(p *corev1.PersistentVolume) { p.Spec.StorageClassName = "x" },
		"pinned elsewhere": func(p *corev1.PersistentVolume) { p.Annotations[api.AnnNode] = "n2" },
		"other provider":   func(p *corev1.PersistentVolume) { p.Annotations[api.AnnProvisionedBy] = "x" },
		"released":         func(p *corev1.PersistentVolume) { p.Status.Phase = corev1.VolumeReleased },
		"failed":           func(p *corev1.PersistentVolume) { p.Status.Phase = corev1.VolumeFailed },
		"deleting":         func(p *corev1.PersistentVolume) { n := metav1.Now(); p.DeletionTimestamp = &n },
		"not local":        func(p *corev1.PersistentVolume) { p.Spec.Local = nil },
	}
	for n, m := range cases {
		p := pvOf("g", "g", "1")
		m(p)
		if a.Mine(p) {
			t.Errorf("%s: taken", n)
		}
	}
}

func TestPathOutsideBaseIsRefused(t *testing.T) {
	for _, path := range []string{"/etc/passwd", base + "/a/b", "/var/mnt/logs/other/x", base + "/../x", base + "/"} {
		pv := pvOf("h", "h", "1048576")
		pv.Spec.Local.Path = path
		a, fv, _, _ := setup(pv, pvcOf("h", ""))
		res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
		if len(res.Errors) != 1 || len(fv.dirs) != 0 {
			t.Errorf("%s: %+v dirs=%v", path, res, fv.dirs)
		}
	}
}

func TestAckIsWrittenOnlyWhenItChanges(t *testing.T) {
	pv := pvOf("i", "i", "1048576")
	a, _, cs, _ := setup(pv, pvcOf("i", ""))
	a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	cs.ClearActions()
	cur, _ := cs.CoreV1().PersistentVolumes().Get(context.Background(), "pv-i", metav1.GetOptions{})
	cs.ClearActions()
	a.SyncAll(context.Background(), []*corev1.PersistentVolume{cur})
	for _, act := range cs.Actions() {
		if act.GetVerb() == "patch" {
			t.Errorf("patched again: %v", act)
		}
	}
}

// clock is a hand-set clock.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestOrphanIsRemovedOnlyAfterTTL(t *testing.T) {
	pv := pvOf("live", "live", "1048576")
	a, fv, _, _ := setup(pv, pvcOf("live", ""))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 15 * time.Minute
	// "gone" has our marker and no PV; "foreign" has no marker; "live" has a PV.
	fv.dirs["gone"], fv.owner["gone"] = 1, "uid-gone"
	fv.dirs["foreign"], fv.owner["foreign"] = 1, ""
	list := []*corev1.PersistentVolume{pv}
	ctx := context.Background()

	res := a.SyncAll(ctx, list)
	if len(fv.removed) != 0 || res.Stats.Orphans != 1 {
		t.Fatalf("first sight: removed %v, orphans %d", fv.removed, res.Stats.Orphans)
	}
	ck.t = ck.t.Add(14 * time.Minute)
	res = a.SyncAll(ctx, list)
	if len(fv.removed) != 0 || res.Stats.OldestOrphan != 14*time.Minute {
		t.Fatalf("before the TTL: removed %v, oldest %v", fv.removed, res.Stats.OldestOrphan)
	}
	ck.t = ck.t.Add(2 * time.Minute)
	res = a.SyncAll(ctx, list)
	if len(fv.removed) != 1 || fv.removed[0] != "gone" || res.Removed != 1 || res.Stats.Orphans != 0 {
		t.Fatalf("after the TTL: removed %v, result %+v", fv.removed, res)
	}
	if _, ok := fv.dirs["foreign"]; !ok {
		t.Error("a directory without the marker was removed")
	}
	if _, ok := fv.dirs["live"]; !ok {
		t.Error("a directory with a PV was removed")
	}
}

func TestOrphanTimerResetsWhenThePVComesBack(t *testing.T) {
	pv := pvOf("back", "back", "1048576")
	a, fv, _, _ := setup(pv, pvcOf("back", ""))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["back"], fv.owner["back"] = 1, string(pv.UID)
	ctx := context.Background()
	a.SyncAll(ctx, nil) // the PV is missing from the list
	ck.t = ck.t.Add(9 * time.Minute)
	a.SyncAll(ctx, []*corev1.PersistentVolume{pv}) // it is back
	ck.t = ck.t.Add(9 * time.Minute)
	a.SyncAll(ctx, nil) // missing again: the clock starts anew
	if len(fv.removed) != 0 {
		t.Fatalf("removed %v although the PV was seen again", fv.removed)
	}
}

func TestOrphanIsKeptWhenTheAPIServerStillHasThePV(t *testing.T) {
	pv := pvOf("stale", "stale", "1048576")
	a, fv, _, _ := setup(pv, pvcOf("stale", "")) // the fake API server has the PV
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["stale"], fv.owner["stale"] = 1, string(pv.UID)
	ctx := context.Background()
	a.SyncAll(ctx, nil) // a cache that is behind: the list is empty
	ck.t = ck.t.Add(time.Hour)
	res := a.SyncAll(ctx, nil)
	if len(fv.removed) != 0 {
		t.Fatalf("removed %v against the API server", fv.removed)
	}
	if len(res.Errors) == 0 {
		t.Error("the refusal must be reported")
	}
}

func TestPruneOnlyUnusedVolumesAndOnlyWhenSet(t *testing.T) {
	pvA, pvB := pvOf("busy", "busy", "1048576"), pvOf("idle", "idle", "1048576")
	a, fv, _, _ := setup(pvA, pvB, pvcOf("busy", ""), pvcOf("idle", ""))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	list := []*corev1.PersistentVolume{pvA, pvB}
	used := map[string]bool{"app/pvc-busy": true}
	a.PodsUsing = func() (map[string]bool, error) { return used, nil }
	ctx := context.Background()

	a.SyncAll(ctx, list) // maxFileAge is not set
	ck.t = ck.t.Add(time.Hour)
	res := a.SyncAll(ctx, list)
	if len(fv.pruned) != 0 || res.Pruned != 0 {
		t.Fatalf("pruned without maxFileAge: %v", fv.pruned)
	}
	a.Params.MaxFileAge = 48 * time.Hour
	res = a.SyncAll(ctx, list)
	if _, ok := fv.pruned["busy"]; ok {
		t.Error("pruned a volume that a pod uses")
	}
	cut, ok := fv.pruned["idle"]
	if !ok || !cut.Equal(ck.t.Add(-48*time.Hour)) || res.Pruned != 2 {
		t.Errorf("idle volume: cutoff %v ok=%v pruned=%d", cut, ok, res.Pruned)
	}
	for _, v := range res.Stats.Volumes {
		if v.Name == "busy" && v.Unused != 0 || v.Name == "idle" && v.Unused != time.Hour {
			t.Errorf("unused time of %s: %v", v.Name, v.Unused)
		}
	}
}

func TestNoPruneWhenThePodListIsUnknownOrTheVolumeIsRecentlyUnused(t *testing.T) {
	pv := pvOf("x", "x", "1048576")
	a, fv, _, _ := setup(pv, pvcOf("x", ""))
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.MaxFileAge = 2 * time.Hour
	list := []*corev1.PersistentVolume{pv}
	ctx := context.Background()
	a.SyncAll(ctx, list) // PodsUsing is nil
	ck.t = ck.t.Add(time.Hour)
	a.SyncAll(ctx, list)
	a.PodsUsing = func() (map[string]bool, error) { return nil, errors.New("no informer") }
	res := a.SyncAll(ctx, list)
	if len(fv.pruned) != 0 || len(res.Errors) == 0 {
		t.Errorf("pruned %v with errors %v", fv.pruned, res.Errors)
	}
	a.PodsUsing = func() (map[string]bool, error) { return map[string]bool{}, nil }
	a.SyncAll(ctx, list) // first sight as unused
	if len(fv.pruned) != 0 {
		t.Errorf("pruned at once, before %s of idleness", minUnused)
	}
}

func TestStatsCarryUsageAndRequest(t *testing.T) {
	pv := pvOf("s", "s", "1048576")
	a, fv, _, _ := setup(pv, pvcOf("s", "3Mi"))
	fv.usage = xfsquota.Usage{UsedBytes: 5 << 20, HardBytes: 3 << 20, UsedInodes: 7}
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Stats.Volumes) != 1 {
		t.Fatalf("%+v", res.Stats)
	}
	v := res.Stats.Volumes[0]
	if v.Requested != 3<<20 || v.Used != 5<<20 || v.Limit != 3<<20 || v.Inodes != 7 || !v.Over || v.Namespace != "app" || v.PVC != "pvc-s" {
		t.Errorf("%+v", v)
	}
	if v.Unused != -1 || res.Stats.AppliedSum != 3<<20 {
		t.Errorf("unused %v sum %d", v.Unused, res.Stats.AppliedSum)
	}
}

func TestPinnedAndFloatingClasses(t *testing.T) {
	a, _, _, _ := setup()
	a.AlsoClasses = []string{"node-scratch-any"}
	other := pvOf("o", "o", "1")
	other.Spec.StorageClassName = "node-scratch-any"
	if !a.Mine(other) {
		t.Error("a PV of the second class is not mine")
	}
	mine := pvOf("p", "p", "1")
	mine.Annotations[api.AnnNode] = "n1"
	if !a.Mine(mine) {
		t.Error("a PV pinned to this node is not mine")
	}
	away := pvOf("q", "q", "1")
	away.Annotations[api.AnnNode] = "n2"
	if a.Mine(away) {
		t.Error("a PV pinned to another node is mine")
	}
}

func TestPinnedElsewhereMakesNoDirectoryAndNoAck(t *testing.T) {
	pv := pvOf("r", "r", "1048576")
	pv.Annotations[api.AnnNode] = "n2"
	a, fv, cs, _ := setup(pv, pvcOf("r", "5Mi"))
	res := a.SyncAll(context.Background(), []*corev1.PersistentVolume{pv})
	if len(res.Errors) != 0 || res.Applied != 0 || len(fv.dirs) != 0 {
		t.Fatalf("%+v dirs=%v", res, fv.dirs)
	}
	if got := ackOf(t, cs, "pv-r"); got != "" {
		t.Errorf("ack %q from a node that is not the pin", got)
	}
}

// A volume that was moved away leaves its directory on the source node. While a
// PV says "moved-from=<this node>:<dir>:<old UID>", it is a rollback copy, not an
// orphan (SPEC 5.5, step 6).
func movedPV(name, from, dir, oldUID string) *corev1.PersistentVolume {
	pv := pvOf(name, name, "1048576")
	pv.Annotations[api.AnnNode] = "n2"
	pv.Annotations[api.AnnMovedFrom] = from + ":" + dir + ":" + oldUID
	return pv
}

func TestRollbackCopyIsNotAnOrphanWhileAPVNamesIt(t *testing.T) {
	pv := movedPV("moved", "n1", "app_pvc-moved_olduid", "olduid") // pinned to n2, comes from n1 (this agent)
	a, fv, _, _ := setup(pv)
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["app_pvc-moved_olduid.moved"], fv.owner["app_pvc-moved_olduid.moved"] = 1, "olduid"
	ctx := context.Background()
	list := []*corev1.PersistentVolume{pv}

	res := a.SyncAll(ctx, list)
	if res.Stats.Orphans != 0 || res.Stats.Kept != 1 {
		t.Fatalf("first sight: orphans %d, kept %d", res.Stats.Orphans, res.Stats.Kept)
	}
	ck.t = ck.t.Add(48 * time.Hour)
	res = a.SyncAll(ctx, list)
	if len(fv.removed) != 0 || res.Removed != 0 {
		t.Fatalf("a kept rollback copy was removed: %v", fv.removed)
	}
	if res.Stats.Kept != 1 || res.Stats.OldestKept != 48*time.Hour {
		t.Fatalf("kept %d, oldest %v", res.Stats.Kept, res.Stats.OldestKept)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %v", res.Errors)
	}
}

func TestRollbackCopyBecomesAnOrphanWhenTheAnnotationGoes(t *testing.T) {
	pv := movedPV("moved", "n1", "d", "olduid")
	a, fv, cs, _ := setup(pv)
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["d.moved"], fv.owner["d.moved"] = 1, "olduid"
	ctx := context.Background()
	a.SyncAll(ctx, []*corev1.PersistentVolume{pv})
	ck.t = ck.t.Add(24 * time.Hour)

	after := pv.DeepCopy()
	delete(after.Annotations, api.AnnMovedFrom) // the provisioner took it off (confirm or rollbackTTL)
	if _, err := cs.CoreV1().PersistentVolumes().Update(ctx, after, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	res := a.SyncAll(ctx, []*corev1.PersistentVolume{after})
	if len(fv.removed) != 0 || res.Stats.Orphans != 1 || res.Stats.Kept != 0 {
		t.Fatalf("the clock of orphanTTL must start now: removed %v, orphans %d, kept %d", fv.removed, res.Stats.Orphans, res.Stats.Kept)
	}
	ck.t = ck.t.Add(11 * time.Minute)
	res = a.SyncAll(ctx, []*corev1.PersistentVolume{after})
	if len(fv.removed) != 1 || res.Removed != 1 {
		t.Fatalf("after orphanTTL: removed %v", fv.removed)
	}
}

func TestMovedFromOfAnotherNodeKeepsNothing(t *testing.T) {
	pv := movedPV("moved", "n3", "d", "olduid") // the source was n3, not this node
	a, fv, _, _ := setup(pv)
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["d"], fv.owner["d"] = 1, "olduid"
	ctx := context.Background()
	list := []*corev1.PersistentVolume{pv}
	a.SyncAll(ctx, list)
	ck.t = ck.t.Add(11 * time.Minute)
	res := a.SyncAll(ctx, list)
	if len(fv.removed) != 1 || res.Stats.Kept != 0 {
		t.Fatalf("the directory is an orphan here: removed %v, kept %d", fv.removed, res.Stats.Kept)
	}
}

func TestBadMovedFromKeepsNothingAndOtherUIDsAreNotKept(t *testing.T) {
	good := movedPV("a", "n1", "d", "olduid")
	bad := movedPV("b", "n1", "d", "x")
	bad.Annotations[api.AnnMovedFrom] = "n1:d" // two parts
	notOurs := movedPV("c", "n1", "d", "thirduid")
	delete(notOurs.Annotations, api.AnnProvisionedBy) // not a PV of this add-on
	a, fv, _, _ := setup(good, bad, notOurs)
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["kept"], fv.owner["kept"] = 1, "olduid"
	fv.dirs["x"], fv.owner["x"] = 1, "x"
	fv.dirs["thirdold"], fv.owner["thirdold"] = 1, "thirduid"
	ctx := context.Background()
	list := []*corev1.PersistentVolume{good, bad, notOurs}
	a.SyncAll(ctx, list)
	ck.t = ck.t.Add(11 * time.Minute)
	res := a.SyncAll(ctx, list)
	if _, ok := fv.dirs["kept"]; !ok || res.Stats.Kept != 1 {
		t.Fatalf("the named directory must stay (kept %d)", res.Stats.Kept)
	}
	if _, ok := fv.dirs["x"]; ok {
		t.Error("a bad annotation kept a directory")
	}
	if _, ok := fv.dirs["thirdold"]; ok {
		t.Error("a PV that is not of this add-on kept a directory")
	}
}

func TestStaleCacheCannotRemoveAKeptDirectory(t *testing.T) {
	pv := movedPV("moved", "n1", "d", "olduid")
	a, fv, _, _ := setup(pv) // the API server has the PV, the cache list does not
	ck := &clock{t: time.Unix(1_000_000, 0)}
	a.Now = ck.now
	a.Params.OrphanTTL = 10 * time.Minute
	fv.dirs["d.moved"], fv.owner["d.moved"] = 1, "olduid"
	ctx := context.Background()
	a.SyncAll(ctx, nil)
	ck.t = ck.t.Add(time.Hour)
	res := a.SyncAll(ctx, nil)
	if len(fv.removed) != 0 {
		t.Fatalf("removed %v against the API server", fv.removed)
	}
	if len(res.Errors) == 0 {
		t.Error("the refusal must be reported")
	}
}
