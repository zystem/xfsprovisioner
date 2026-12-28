package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/volume"
)

// The source node of a move (SPEC 5.5, steps 2 and 3): this agent pushes the directory of the volume to
// the door of the target node while the pod runs (movePasses times), says when no pod uses the volume,
// renames the directory to <directory>.moved and sends the last, checked pass. The provisioner reads the
// signals on the PV (move-passes-done, move-source-idle, move-final-done, move-error) and does the switch.

// PushRequest is one run of rsync for the move of one volume.
type PushRequest struct {
	PV        string // the name of the PV
	Target    string // the target node
	Dir       string // absolute path of the directory to send
	Final     bool   // the last pass: --checksum
	Bandwidth uint64 // bytes per second, 0 means no limit
}

// maxPushFailures is how many failed runs in a row (not counting a busy door) fail the move.
const maxPushFailures = 8

// pushRun is what this agent knows about the runs for one PV.
type pushRun struct {
	uid      string // the UID of the PV: a PV that replaced it starts again
	running  bool
	failures int
	nextTry  time.Time
}

type sourceState struct {
	mu        sync.Mutex
	pushes    map[string]*pushRun  // PV name -> runs
	idleSince map[string]time.Time // PV name -> since when no pod uses the PVC
}

// movingAway says whether pv is a volume of this node that is being moved to another node and has not
// been switched yet.
func (a *Agent) movingAway(pv *corev1.PersistentVolume) bool {
	// Only the classes this agent serves, as in Mine and movingHere.
	if !a.serves(pv.Spec.StorageClassName) || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName || pv.DeletionTimestamp != nil || pv.Spec.Local == nil {
		return false
	}
	to := pv.Annotations[api.AnnMoveTarget]
	if to == "" || to == a.Node || pv.Annotations[api.AnnNode] != a.Node {
		return false
	}
	switch pv.Annotations[api.AnnMoveState] {
	case "copying", "ready-to-stop", "final-copy":
		return true
	}
	return false
}

// movedInfo returns the renamed directory of pv, when it is there with the marker of pv.
func movedInfo(infos []volume.Info, name, uid string) (volume.Info, bool) {
	for _, i := range infos {
		if i.Name == name+volume.MovedSuffix && i.PVUID == uid {
			return i, true
		}
	}
	return volume.Info{}, false
}

// takenInfo reports a directory of another owner under name.
func takenInfo(infos []volume.Info, name string) bool {
	for _, i := range infos {
		if i.Name == name {
			return true
		}
	}
	return false
}

// sourceSyncAll does the part of the source node for every PV that is moving away.
func (a *Agent) sourceSyncAll(ctx context.Context, infos []volume.Info, pvs []*corev1.PersistentVolume) ([]volume.Info, []error) {
	var errs []error
	a.src.mu.Lock()
	if a.src.pushes == nil {
		a.src.pushes, a.src.idleSince = map[string]*pushRun{}, map[string]time.Time{}
	}
	a.src.mu.Unlock()
	for _, pv := range pvs {
		if !a.movingAway(pv) {
			a.forgetMove(pv.Name)
			continue
		}
		var err error
		if infos, err = a.sourceStep(ctx, infos, pv); err != nil {
			a.Events.Eventf(pv, corev1.EventTypeWarning, "VolumeFailed", "node %s: move away: %v", a.Node, err)
			errs = append(errs, fmt.Errorf("%s: %w", pv.Name, err))
		}
	}
	return infos, errs
}

func (a *Agent) forgetMove(pv string) {
	a.src.mu.Lock()
	delete(a.src.pushes, pv)
	delete(a.src.idleSince, pv)
	a.src.mu.Unlock()
}

// used says whether a pod of this node uses the PVC of pv; known is false when that cannot be told.
func (a *Agent) used(pv *corev1.PersistentVolume) (used, known bool) {
	if a.PodsUsing == nil || pv.Spec.ClaimRef == nil {
		return false, false
	}
	pods, err := a.PodsUsing()
	if err != nil {
		return false, false
	}
	return pods[pv.Spec.ClaimRef.Namespace+"/"+pv.Spec.ClaimRef.Name], true
}

func (a *Agent) sourceStep(ctx context.Context, infos []volume.Info, pv *corev1.PersistentVolume) ([]volume.Info, error) {
	pa := pv.Annotations
	if pa[api.AnnMoveError] != "" {
		return infos, nil // the provisioner fails the move and clears the signals
	}
	dir, name := filepath.Split(pv.Spec.Local.Path)
	if filepath.Clean(dir) != a.Params.BasePath || name == "" {
		return infos, a.moveFailed(ctx, pv, fmt.Errorf("path %s is not directly under %s", pv.Spec.Local.Path, a.Params.BasePath))
	}
	if a.Push == nil {
		return infos, a.moveFailed(ctx, pv, errors.New("this agent cannot send a volume (no door client)"))
	}
	uid := string(pv.UID)
	_, renamed := movedInfo(infos, name, uid)
	switch pa[api.AnnMoveState] {
	case "copying":
		n, _ := strconv.Atoi(pa[api.AnnMovePassesDone])
		if n >= a.Params.MovePasses || pa[api.AnnMoveIncoming] != pa[api.AnnMoveTarget] || renamed {
			return infos, nil
		}
		a.startPush(pv, PushRequest{PV: pv.Name, Target: pa[api.AnnMoveTarget], Dir: filepath.Join(a.Params.BasePath, name), Bandwidth: a.Params.MoveBandwidth},
			api.AnnMovePassesDone, strconv.Itoa(n+1))
	case "ready-to-stop":
		if renamed {
			return infos, nil
		}
		_, err := a.watchIdle(ctx, pv, false)
		return infos, err
	case "final-copy":
		if !renamed {
			if pa[api.AnnMoveSourceIdle] == "" {
				return infos, nil // the provisioner is going back to ready-to-stop
			}
			if withdrawn, err := a.watchIdle(ctx, pv, true); err != nil || withdrawn {
				return infos, err
			}
			// Nothing is renamed over a directory of another owner, such as the rollback copy of an older move.
			if takenInfo(infos, name+volume.MovedSuffix) {
				return infos, a.moveFailed(ctx, pv, fmt.Errorf("directory %s%s exists on node %s (the rollback copy of an older move?)", name, volume.MovedSuffix, a.Node))
			}
			if err := a.Volumes.Rename(name, name+volume.MovedSuffix); err != nil {
				return infos, fmt.Errorf("rename %s: %w", name, err)
			}
			a.log().Info("volume renamed for the last pass of a move", "volume", name, "to", name+volume.MovedSuffix)
			var err error
			if infos, err = a.Volumes.Scan(); err != nil {
				return infos, err
			}
		}
		if pa[api.AnnMoveFinalDone] != "" {
			return infos, nil
		}
		a.startPush(pv, PushRequest{PV: pv.Name, Target: pa[api.AnnMoveTarget], Dir: filepath.Join(a.Params.BasePath, name+volume.MovedSuffix), Final: true, Bandwidth: a.Params.MoveBandwidth},
			api.AnnMoveFinalDone, a.now().UTC().Format(time.RFC3339))
	}
	return infos, nil
}

// watchIdle writes move-source-idle once no pod has used the PVC for moveQuiet, and takes it back when a
// pod uses the PVC again before the directory is renamed (withdrawn is true then). recheck is true in
// final-copy: the signal is already there and only a pod that is back matters.
func (a *Agent) watchIdle(ctx context.Context, pv *corev1.PersistentVolume, recheck bool) (withdrawn bool, err error) {
	used, known := a.used(pv)
	if !known {
		return false, nil
	}
	a.src.mu.Lock()
	defer a.src.mu.Unlock()
	if used {
		delete(a.src.idleSince, pv.Name)
		if pv.Annotations[api.AnnMoveSourceIdle] != "" {
			return true, a.patchPVNull(ctx, pv.Name, api.AnnMoveSourceIdle)
		}
		return false, nil
	}
	if recheck {
		return false, nil
	}
	since, ok := a.src.idleSince[pv.Name]
	if !ok {
		since = a.now()
		a.src.idleSince[pv.Name] = since
	}
	if pv.Annotations[api.AnnMoveSourceIdle] == "" && a.now().Sub(since) >= a.Params.MoveQuiet {
		return false, a.patchPV(ctx, pv.Name, map[string]string{api.AnnMoveSourceIdle: since.UTC().Format(time.RFC3339)})
	}
	return false, nil
}

func (a *Agent) patchPVNull(ctx context.Context, name, key string) error {
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: nil}}})
	_, err := a.Client.CoreV1().PersistentVolumes().Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// startPush starts one run in the background unless one runs or it is too early to try again. When it
// succeeds it writes key=value on the PV, if the same move still runs.
func (a *Agent) startPush(pv *corev1.PersistentVolume, req PushRequest, key, value string) {
	a.src.mu.Lock()
	defer a.src.mu.Unlock()
	run := a.src.pushes[pv.Name]
	if run == nil || run.uid != string(pv.UID) {
		run = &pushRun{uid: string(pv.UID)}
		a.src.pushes[pv.Name] = run
	}
	if run.running || a.now().Before(run.nextTry) {
		return
	}
	run.running = true
	base := a.Background
	if base == nil {
		base = context.Background()
	}
	snapshot := pv.DeepCopy()
	go func() {
		out, err := a.Push(base, req)
		a.src.mu.Lock()
		run.running = false
		if err == nil {
			run.failures = 0
			a.src.mu.Unlock()
			a.log().Info("pushed a volume", "volume", req.PV, "to", req.Target, "final", req.Final, "summary", summary(out))
			if err := a.signalIfSame(base, snapshot, key, value); err != nil {
				a.log().Error("write the signal of a move", "volume", req.PV, "key", key, "error", err)
			}
			return
		}
		// A door that is busy (a run that was killed still holds it for a moment) is no failure of the move.
		if !strings.Contains(err.Error(), "BUSY") {
			run.failures++
		}
		run.nextTry = a.now().Add(min(time.Duration(run.failures+1)*10*time.Second, 2*time.Minute))
		failures := run.failures
		a.src.mu.Unlock()
		a.log().Warn("push of a volume failed", "volume", req.PV, "to", req.Target, "final", req.Final, "failures", failures, "error", err)
		if failures >= maxPushFailures {
			if ferr := a.moveFailed(base, snapshot, fmt.Errorf("sending the volume failed %d times: %v", failures, err)); ferr != nil {
				a.log().Warn("could not write move-error", "volume", req.PV, "error", ferr)
			}
		}
	}()
}

// signalIfSame writes the signal only when the PV is still the one that was pushed and its move runs to
// the same node: a move that was cancelled meanwhile must not get a stale signal.
func (a *Agent) signalIfSame(ctx context.Context, snap *corev1.PersistentVolume, key, value string) error {
	for range 5 {
		cur, err := a.Client.CoreV1().PersistentVolumes().Get(ctx, snap.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.UID != snap.UID || !a.movingAway(cur) || cur.Annotations[api.AnnMoveTarget] != snap.Annotations[api.AnnMoveTarget] {
			return nil
		}
		b, _ := json.Marshal(map[string]any{"metadata": map[string]any{
			"resourceVersion": cur.ResourceVersion, "annotations": map[string]string{key: value}}})
		_, err = a.Client.CoreV1().PersistentVolumes().Patch(ctx, snap.Name, types.MergePatchType, b, metav1.PatchOptions{})
		if apierrors.IsConflict(err) {
			continue
		}
		return err
	}
	return errors.New("the PV kept changing")
}

// summary picks the line of "--stats" that says how much was sent.
func summary(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "Total transferred file size") {
			return strings.TrimSpace(l)
		}
	}
	return ""
}
