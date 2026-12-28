package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/zystem/xfsprovisioner/internal/api"
)

// The agent of these tests is on n1 and the volume is moved from it to n2.

func leavingPV(state string) *corev1.PersistentVolume {
	pv := pvOf("mv", "mv", "1048576")
	pv.Annotations[api.AnnNode] = "n1"
	pv.Annotations[api.AnnMoveTarget] = "n2"
	pv.Annotations[api.AnnMoveIncoming] = "n2"
	pv.Annotations[api.AnnMoveState] = state
	return pv
}

// pusher is the fake door client: it records requests and answers with what the test says.
type pusher struct {
	mu   sync.Mutex
	reqs []PushRequest
	err  error
}

func (p *pusher) push(_ context.Context, r PushRequest) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, r)
	return "Total transferred file size: 10 bytes", p.err
}

func (p *pusher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

func (p *pusher) setErr(e error) {
	p.mu.Lock()
	p.err = e
	p.mu.Unlock()
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func sourceSetup(pv *corev1.PersistentVolume, used bool) (*Agent, *fakeVolumes, *fake.Clientset, *pusher, *fakeClock) {
	a, fv, cs, _ := setup(pv, pvcOf("mv", "1048576"))
	a.Params.MovePasses, a.Params.MoveQuiet = 2, 15*time.Second
	p := &pusher{}
	a.Push = p.push
	clk := &fakeClock{t: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	a.Now = clk.now
	a.PodsUsing = func() (map[string]bool, error) {
		if used {
			return map[string]bool{"app/pvc-mv": true}, nil
		}
		return map[string]bool{}, nil
	}
	fv.dirs["mv"], fv.owner["mv"] = 1048576, "uid-mv"
	return a, fv, cs, p, clk
}

func getPV(t *testing.T, cs *fake.Clientset) *corev1.PersistentVolume {
	t.Helper()
	pv, err := cs.CoreV1().PersistentVolumes().Get(context.Background(), "pv-mv", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pv
}

func syncPV(a *Agent, cs *fake.Clientset, t *testing.T) Result {
	t.Helper()
	return a.SyncAll(context.Background(), []*corev1.PersistentVolume{getPV(t, cs)})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func TestSourcePassesWhileThePodRuns(t *testing.T) {
	a, fv, cs, p, _ := sourceSetup(leavingPV("copying"), true)
	syncPV(a, cs, t)
	eventually(t, "pass 1 signal", func() bool { return getPV(t, cs).Annotations[api.AnnMovePassesDone] == "1" })
	if r := p.reqs[0]; r.Final || r.Target != "n2" || r.Dir != base+"/mv" || r.PV != "pv-mv" {
		t.Errorf("request: %+v", r)
	}
	syncPV(a, cs, t)
	eventually(t, "pass 2 signal", func() bool { return getPV(t, cs).Annotations[api.AnnMovePassesDone] == "2" })
	syncPV(a, cs, t)
	time.Sleep(50 * time.Millisecond)
	if p.count() != 2 {
		t.Errorf("%d runs, want 2 (movePasses)", p.count())
	}
	if _, ok := fv.dirs["mv"]; !ok || len(fv.dirs) != 1 {
		t.Errorf("the directory was touched while the pod runs: %v", fv.dirs)
	}
}

func TestSourceWaitsForTheIncomingDirectory(t *testing.T) {
	pv := leavingPV("copying")
	delete(pv.Annotations, api.AnnMoveIncoming)
	a, _, cs, p, _ := sourceSetup(pv, true)
	syncPV(a, cs, t)
	time.Sleep(30 * time.Millisecond)
	if p.count() != 0 {
		t.Fatal("it sent data before the target said its directory is ready")
	}
}

func TestSourceWritesNoSignalForACancelledMove(t *testing.T) {
	a, _, cs, _, _ := sourceSetup(leavingPV("copying"), true)
	release := make(chan struct{})
	a.Push = func(context.Context, PushRequest) (string, error) { <-release; return "", nil }
	syncPV(a, cs, t)
	// The caller takes move-to away and the provisioner clears the move while rsync still runs.
	pv := getPV(t, cs)
	for _, k := range []string{api.AnnMoveTarget, api.AnnMoveState, api.AnnMoveIncoming} {
		delete(pv.Annotations, k)
	}
	if _, err := cs.CoreV1().PersistentVolumes().Update(context.Background(), pv, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	time.Sleep(100 * time.Millisecond)
	if v := getPV(t, cs).Annotations[api.AnnMovePassesDone]; v != "" {
		t.Fatalf("a stale signal was written: %q", v)
	}
}

func TestSourceSaysWhenNoPodUsesTheVolume(t *testing.T) {
	pv := leavingPV("ready-to-stop")
	a, _, cs, p, clk := sourceSetup(pv, false)
	syncPV(a, cs, t)
	if getPV(t, cs).Annotations[api.AnnMoveSourceIdle] != "" {
		t.Fatal("idle at once: moveQuiet was not waited for")
	}
	clk.add(10 * time.Second)
	syncPV(a, cs, t)
	if getPV(t, cs).Annotations[api.AnnMoveSourceIdle] != "" {
		t.Fatal("idle after 10 s of 15")
	}
	clk.add(6 * time.Second)
	syncPV(a, cs, t)
	if got := getPV(t, cs).Annotations[api.AnnMoveSourceIdle]; got != "2026-12-14T12:00:00Z" {
		t.Fatalf("idle since %q, want the time since when no pod used it", got)
	}
	if p.count() != 0 {
		t.Error("data was sent in ready-to-stop")
	}
}

func TestSourceIdleTimerRestartsWhenAPodComesBack(t *testing.T) {
	a, _, cs, _, clk := sourceSetup(leavingPV("ready-to-stop"), false)
	syncPV(a, cs, t)
	clk.add(10 * time.Second)
	used := true
	a.PodsUsing = func() (map[string]bool, error) { return map[string]bool{"app/pvc-mv": used}, nil }
	syncPV(a, cs, t)
	used = false
	clk.add(10 * time.Second)
	syncPV(a, cs, t)
	if getPV(t, cs).Annotations[api.AnnMoveSourceIdle] != "" {
		t.Fatal("the quiet time counted from before the pod came back")
	}
	clk.add(16 * time.Second)
	syncPV(a, cs, t)
	if getPV(t, cs).Annotations[api.AnnMoveSourceIdle] == "" {
		t.Fatal("no idle signal after a quiet time")
	}
}

func idlePV(state string) *corev1.PersistentVolume {
	pv := leavingPV(state)
	pv.Annotations[api.AnnMoveSourceIdle] = "2026-12-14T11:59:00Z"
	return pv
}

func TestSourceRenamesThenSendsTheLastPass(t *testing.T) {
	a, fv, cs, p, _ := sourceSetup(idlePV("final-copy"), false)
	res := syncPV(a, cs, t)
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	if _, ok := fv.dirs["mv"]; ok {
		t.Fatal("the directory was not renamed: a pod could still start on it")
	}
	if fv.owner["mv.moved"] != "uid-mv" {
		t.Fatalf("the renamed directory lost its marker: %v", fv.owner)
	}
	eventually(t, "final signal", func() bool { return getPV(t, cs).Annotations[api.AnnMoveFinalDone] != "" })
	r := p.reqs[0]
	if !r.Final || r.Dir != base+"/mv.moved" {
		t.Errorf("request: %+v", r)
	}
	// The next pass must not make an empty directory in place of the renamed one.
	syncPV(a, cs, t)
	if _, ok := fv.dirs["mv"]; ok {
		t.Fatal("an empty directory was made in place of the renamed one")
	}
	if p.count() != 1 {
		t.Errorf("%d runs after the last pass was done", p.count())
	}
}

func TestSourceGoesBackWhenAPodReturnsBeforeTheRename(t *testing.T) {
	a, fv, cs, p, _ := sourceSetup(idlePV("final-copy"), true)
	syncPV(a, cs, t)
	if _, ok := fv.dirs["mv"]; !ok {
		t.Fatal("renamed although a pod uses the volume")
	}
	if getPV(t, cs).Annotations[api.AnnMoveSourceIdle] != "" {
		t.Fatal("the idle signal was not withdrawn, the provisioner would not go back to ready-to-stop")
	}
	if p.count() != 0 {
		t.Error("sent data")
	}
}

func TestSourceDoesNotRenameWithoutTheIdleSignal(t *testing.T) {
	a, fv, cs, _, _ := sourceSetup(leavingPV("final-copy"), false)
	syncPV(a, cs, t)
	if _, ok := fv.dirs["mv"]; !ok {
		t.Fatal("renamed without move-source-idle")
	}
}

func TestSourcePutsTheDirectoryBackWhenTheMoveEndsAfterTheRename(t *testing.T) {
	a, fv, cs, _, _ := sourceSetup(idlePV("final-copy"), false)
	a.Push = func(context.Context, PushRequest) (string, error) { return "", errors.New("down") }
	syncPV(a, cs, t)
	if _, ok := fv.dirs["mv.moved"]; !ok {
		t.Fatal("not renamed")
	}
	// The caller cancelled the move; the provisioner cleared it.
	pv := getPV(t, cs)
	for _, k := range []string{api.AnnMoveTarget, api.AnnMoveState, api.AnnMoveIncoming, api.AnnMoveSourceIdle} {
		delete(pv.Annotations, k)
	}
	_, _ = cs.CoreV1().PersistentVolumes().Update(context.Background(), pv, metav1.UpdateOptions{})
	res := syncPV(a, cs, t)
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	if _, ok := fv.dirs["mv"]; !ok || fv.owner["mv"] != "uid-mv" {
		t.Fatalf("the data did not come back: %v %v", fv.dirs, fv.owner)
	}
	if _, ok := fv.dirs["mv.moved"]; ok {
		t.Fatal("both directories exist")
	}
}

func TestSourceFailsTheMoveWhenARollbackCopyIsInTheWay(t *testing.T) {
	a, fv, cs, p, _ := sourceSetup(idlePV("final-copy"), false)
	fv.dirs["mv.moved"], fv.owner["mv.moved"] = 1, "uid-older"
	syncPV(a, cs, t)
	if got := getPV(t, cs).Annotations[api.AnnMoveError]; got == "" {
		t.Fatal("no move-error")
	}
	if _, ok := fv.dirs["mv"]; !ok || p.count() != 0 {
		t.Fatal("it renamed or sent although the name was taken")
	}
}

func TestSourceRetriesAndFailsAfterManyErrorsButNotForABusyDoor(t *testing.T) {
	a, _, cs, p, clk := sourceSetup(leavingPV("copying"), true)
	p.setErr(errors.New("rsync: exit status 5: the door answered \"BUSY\""))
	for range maxPushFailures + 3 {
		syncPV(a, cs, t)
		time.Sleep(20 * time.Millisecond)
		clk.add(3 * time.Minute)
	}
	if getPV(t, cs).Annotations[api.AnnMoveError] != "" {
		t.Fatal("a busy door failed the move")
	}
	p.setErr(errors.New("rsync: exit status 12"))
	for range maxPushFailures + 1 {
		syncPV(a, cs, t)
		time.Sleep(20 * time.Millisecond)
		clk.add(3 * time.Minute)
	}
	eventually(t, "move-error", func() bool { return getPV(t, cs).Annotations[api.AnnMoveError] != "" })
}

func TestSourceWaitsBetweenTries(t *testing.T) {
	a, _, cs, p, clk := sourceSetup(leavingPV("copying"), true)
	p.setErr(errors.New("rsync: exit status 12"))
	syncPV(a, cs, t)
	eventually(t, "first try", func() bool { return p.count() == 1 })
	time.Sleep(20 * time.Millisecond)
	syncPV(a, cs, t)
	time.Sleep(20 * time.Millisecond)
	if p.count() != 1 {
		t.Fatal("tried again at once")
	}
	clk.add(time.Minute)
	syncPV(a, cs, t)
	eventually(t, "second try", func() bool { return p.count() == 2 })
}

func TestSourceDoesNothingForAVolumeThatIsNotMoving(t *testing.T) {
	pv := leavingPV("done")
	a, _, cs, p, _ := sourceSetup(pv, false)
	syncPV(a, cs, t)
	time.Sleep(20 * time.Millisecond)
	if p.count() != 0 {
		t.Fatal("sent data")
	}
}

func TestSourceKeepsTheRenamedDirectoryWhileTheProvisionerSwitches(t *testing.T) {
	// Found on the cluster (2026-12-14): in the state switching the PV is no longer "moving away", and the agent put
	// the directory back while the provisioner was replacing the PV.
	for _, st := range []string{"switching", "done", "failed: x"} {
		a, fv, cs, p, _ := sourceSetup(idlePV(st), false)
		fv.dirs["mv.moved"], fv.owner["mv.moved"] = fv.dirs["mv"], "uid-mv"
		delete(fv.dirs, "mv")
		delete(fv.owner, "mv")
		res := syncPV(a, cs, t)
		if len(res.Errors) != 0 {
			t.Fatalf("%s: %v", st, res.Errors)
		}
		if _, ok := fv.dirs["mv"]; ok {
			t.Fatalf("%s: the directory was put back while the move still holds the PV", st)
		}
		if _, ok := fv.dirs["mv.moved"]; !ok || p.count() != 0 {
			t.Fatalf("%s: dirs %v, runs %d", st, fv.dirs, p.count())
		}
	}
}

// The source side leaves a move of another class alone too (see TestAMoveOfAnotherClassIsLeftAlone).
func TestSourceLeavesAMoveOfAnotherClassAlone(t *testing.T) {
	pv := leavingPV("copying")
	pv.Spec.StorageClassName = "another-class"
	pv.Spec.Local.Path = "/other/base/mv"
	a, _, cs, p, _ := sourceSetup(pv, true)
	res := syncPV(a, cs, t)
	if len(res.Errors) != 0 {
		t.Fatalf("errors for a PV of another class: %v", res.Errors)
	}
	time.Sleep(50 * time.Millisecond)
	if p.count() != 0 {
		t.Fatal("it sent data of a volume of another class")
	}
	if getPV(t, cs).Annotations[api.AnnMoveError] != "" {
		t.Error("move-error was written on a PV of another class")
	}
}
