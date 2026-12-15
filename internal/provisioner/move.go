package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
)

// The states of a move (SPEC 5.5). They are the values of move-state, on the PVC and,
// while a move runs, on the PV.
const (
	stCopying   = "copying"
	stReady     = "ready-to-stop"
	stFinal     = "final-copy"
	stSwitching = "switching"
	stDone      = "done"
	stFailed    = "failed: "
)

// agentSignals are the annotations that the agents write on the PV during a move. They are
// removed when a move starts or stops, so that a later move does not see them.
var agentSignals = []string{api.AnnMoveIncoming, api.AnnMovePassesDone, api.AnnMoveSourceIdle, api.AnnMoveFinalDone, api.AnnMoveError}

func (p *Provisioner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Provisioner) again(pvc *corev1.PersistentVolumeClaim, after time.Duration) {
	if p.Requeue != nil {
		p.Requeue("pvc/"+pvc.Namespace+"/"+pvc.Name, after)
	}
}

// journal is the new PV, kept on the PVC before the old PV is replaced (SPEC 5.5, step 4).
type journal struct {
	OldUID string                  `json:"oldUID"`
	PV     corev1.PersistentVolume `json:"pv"`
}

// SyncMove drives the move of the volume of a PVC. It does nothing unless EnableMove is
// set and the PVC has a move annotation. The agents move the bytes and write their
// signals on the PV; this function only reads them, keeps the state and replaces the PV.
func (p *Provisioner) SyncMove(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	if !p.EnableMove || pvc.DeletionTimestamp != nil || pvc.Spec.VolumeName == "" || pvc.Spec.StorageClassName == nil {
		return nil
	}
	a := pvc.Annotations
	to, state, confirm := a[api.AnnMoveTo], a[api.AnnMoveState], a[api.AnnMoveConfirm]
	if to == "" && state == "" && confirm == "" {
		return nil
	}
	sc, err := p.Classes(*pvc.Spec.StorageClassName)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if sc.Provisioner != api.ProvisionerName {
		return nil
	}
	params, err := class.Parse(sc.Parameters, parseSize)
	if err != nil {
		return nil // SyncPVC reports a bad class
	}
	pv, err := p.Client.CoreV1().PersistentVolumes().Get(ctx, pvc.Spec.VolumeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if state == stSwitching {
			return p.switchPV(ctx, pvc, params) // the old PV is gone, the new one is not made yet
		}
		return nil
	}
	if err != nil {
		return err
	}
	if state == stSwitching {
		return p.switchPV(ctx, pvc, params)
	}
	if err := p.rollback(ctx, pvc, pv, params); err != nil {
		return err
	}

	switch {
	case strings.HasPrefix(state, stFailed):
		if to == "" {
			return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: nil}) // the caller took move-to away: a new try is allowed
		}
		return nil // sticky until move-to is removed
	case state == stCopying || state == stReady || state == stFinal:
		if to != "" && to == pv.Annotations[api.AnnMoveTarget] {
			return p.advance(ctx, pvc, pv, state, params)
		}
		if err := p.cancel(ctx, pvc, pv); err != nil {
			return err
		}
		if to == "" {
			return nil
		}
		// The caller named another node: start again with a PV that has no leftovers.
		if pv, err = p.Client.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{}); err != nil {
			return err
		}
		return p.accept(ctx, pvc, pv, to)
	default: // no state, or done
		if to == "" {
			return nil
		}
		return p.accept(ctx, pvc, pv, to)
	}
}

// accept checks that the move is possible and starts it, or fails it with a reason.
func (p *Provisioner) accept(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, to string) error {
	// A second worker, or a PVC from a cache that is behind, may get here after the move was accepted
	// and the agents have written signals: do not clear them, only bring the PVC up to the PV.
	if st := pv.Annotations[api.AnnMoveState]; pv.Annotations[api.AnnMoveTarget] == to && (st == stCopying || st == stReady || st == stFinal) {
		return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: st})
	}
	reason, err := p.refusal(ctx, pvc, pv, to)
	if err != nil {
		return err
	}
	if reason != "" {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "MoveRefused", "not moving to %s: %s", to, reason)
		return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: stFailed + reason})
	}
	set := map[string]any{api.AnnMoveTarget: to, api.AnnMoveState: stCopying}
	for _, k := range agentSignals {
		set[k] = nil
	}
	if err := p.patchPV(ctx, pv.Name, set); err != nil { // the PV first: a crash leaves no state on the PVC, and the next sync does this again
		return err
	}
	p.Events.Eventf(pvc, corev1.EventTypeNormal, "MoveStarted", "moving the volume from node %s to node %s", pv.Annotations[api.AnnNode], to)
	return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: stCopying})
}

func (p *Provisioner) refusal(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, to string) (string, error) {
	src := pv.Annotations[api.AnnNode]
	switch {
	case pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName:
		return "PV " + pv.Name + " was not made by this add-on", nil
	case pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.UID != pvc.UID:
		return "PV " + pv.Name + " belongs to another claim", nil
	case pv.Status.Phase != corev1.VolumeBound:
		return fmt.Sprintf("PV %s is not Bound (%s)", pv.Name, pv.Status.Phase), nil
	case src == "":
		return "only a pinned volume can move; this one is floating (class with volumeBindingMode Immediate)", nil
	case to == src:
		return "the volume is already on node " + to, nil
	}
	n, err := p.Client.CoreV1().Nodes().Get(ctx, to, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "node " + to + " does not exist", nil
	}
	if err != nil {
		return "", err
	}
	if n.Labels[api.LabelReady] != "true" {
		return "node " + to + " is not ready for volumes (label " + api.LabelReady + " is not true)", nil
	}
	return "", nil
}

// advance reads the signals of the agents and moves a running move one state on.
func (p *Provisioner) advance(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, state string, params class.Params) error {
	pa := pv.Annotations
	if msg := pa[api.AnnMoveError]; msg != "" {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "MoveFailed", "the move to %s failed: %s", pa[api.AnnMoveTarget], msg)
		if err := p.clearMove(ctx, pv.Name); err != nil {
			return err
		}
		return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: stFailed + msg})
	}
	next := ""
	switch state {
	case stCopying:
		if n, err := strconv.Atoi(pa[api.AnnMovePassesDone]); err == nil && n >= params.MovePasses {
			next = stReady
		}
	case stReady:
		if pa[api.AnnMoveSourceIdle] != "" {
			next = stFinal
		}
	case stFinal:
		switch {
		case pa[api.AnnMoveSourceIdle] == "":
			next = stReady // a pod used the volume again before the directory was renamed
		case pa[api.AnnMoveFinalDone] != "":
			return p.beginSwitch(ctx, pvc, pv, params)
		}
	}
	if next == "" {
		return nil
	}
	if err := p.patchPV(ctx, pv.Name, map[string]any{api.AnnMoveState: next}); err != nil {
		return err
	}
	if next == stReady {
		p.Events.Eventf(pvc, corev1.EventTypeNormal, "MoveReadyToStop", "the data is copied to %s; scale the workload to 0 to finish the move", pa[api.AnnMoveTarget])
	}
	return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: next})
}

// beginSwitch writes the journal and the state switching in one patch of the PVC, then
// does the switch.
func (p *Provisioner) beginSwitch(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, params class.Params) error {
	to := pv.Annotations[api.AnnMoveTarget]
	n, err := p.Client.CoreV1().Nodes().Get(ctx, to, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("target node %s: %w", to, err)
	}
	host := n.Labels[api.LabelHostname]
	if host == "" {
		host = n.Name
	}
	j, err := json.Marshal(journal{OldUID: string(pv.UID), PV: *newPVFor(pvc, pv, to, host, p.now())})
	if err != nil {
		return err
	}
	if err := p.patchPV(ctx, pv.Name, map[string]any{api.AnnMoveState: stSwitching}); err != nil {
		return err
	}
	if err := p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: stSwitching, api.AnnMoveJournal: string(j)}); err != nil {
		return err
	}
	return p.switchPV(ctx, p.refreshed(ctx, pvc), params)
}

func (p *Provisioner) refreshed(ctx context.Context, pvc *corev1.PersistentVolumeClaim) *corev1.PersistentVolumeClaim {
	if c, err := p.Client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Get(ctx, pvc.Name, metav1.GetOptions{}); err == nil {
		return c
	}
	return pvc
}

// newPVFor builds the PV that replaces pv: the same name, spec and labels, the claim by UID, the
// target node in the affinity, no acknowledgements and no signals, and the two annotations that
// let the source agent keep the old directory.
func newPVFor(pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, to, host string, now time.Time) *corev1.PersistentVolume {
	dir := ""
	if pv.Spec.Local != nil {
		dir = lastElem(pv.Spec.Local.Path)
	}
	ann := map[string]string{}
	for k, v := range pv.Annotations {
		switch {
		case strings.HasPrefix(k, api.AnnAckPrefix), k == api.AnnMoveTarget, k == api.AnnMoveState,
			k == api.AnnMovedFrom, k == api.AnnMovedAt:
			continue
		}
		skip := false
		for _, s := range agentSignals {
			skip = skip || k == s
		}
		if !skip {
			ann[k] = v
		}
	}
	ann[api.AnnNode] = to
	ann[api.AnnMovedFrom] = pv.Annotations[api.AnnNode] + ":" + dir + ":" + string(pv.UID)
	ann[api.AnnMovedAt] = now.UTC().Format(time.RFC3339)
	labels := map[string]string{}
	for k, v := range pv.Labels {
		labels[k] = v
	}
	spec := *pv.Spec.DeepCopy()
	spec.ClaimRef = &corev1.ObjectReference{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: pvc.Namespace, Name: pvc.Name, UID: pvc.UID}
	if spec.NodeAffinity != nil && spec.NodeAffinity.Required != nil {
		for i := range spec.NodeAffinity.Required.NodeSelectorTerms {
			t := &spec.NodeAffinity.Required.NodeSelectorTerms[i]
			for j := range t.MatchExpressions {
				if t.MatchExpressions[j].Key == api.LabelHostname {
					t.MatchExpressions[j].Values = []string{host}
				}
			}
		}
	}
	return &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: pv.Name, Labels: labels, Annotations: ann}, Spec: spec}
}

func lastElem(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// parseJournal reads the journal on the PVC. The annotation can be edited by the owner of the PVC, so whatever is in it is input, not
// something this program wrote.
func parseJournal(raw string) (journal, error) {
	var j journal
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return journal{}, err
	}
	if j.OldUID == "" || j.PV.Name == "" {
		return journal{}, errors.New("the journal has no old UID or no PV name")
	}
	return j, nil
}

// switchPV replaces the PV by the one in the journal. Every step reads the cluster and
// can be run again after a crash: no journal entry is needed besides the one on the PVC.
func (p *Provisioner) switchPV(ctx context.Context, pvc *corev1.PersistentVolumeClaim, params class.Params) error {
	j, err := parseJournal(pvc.Annotations[api.AnnMoveJournal])
	if err != nil {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "MoveFailed", "the journal of the move is not readable: %v", err)
		return fmt.Errorf("journal of %s/%s: %v", pvc.Namespace, pvc.Name, err)
	}
	pvs := p.Client.CoreV1().PersistentVolumes()
	cur, err := pvs.Get(ctx, j.PV.Name, metav1.GetOptions{})
	switch {
	case err != nil && !apierrors.IsNotFound(err):
		return err
	case err == nil && string(cur.UID) == j.OldUID:
		// The old PV is still there. Nothing may remove the data when it goes.
		if cur.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain {
			patch := []byte(`{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}`)
			if _, err := pvs.Patch(ctx, cur.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
				return fmt.Errorf("retain PV %s: %w", cur.Name, err)
			}
		}
		if cur.DeletionTimestamp == nil {
			if err := pvs.Delete(ctx, cur.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete PV %s: %w", cur.Name, err)
			}
		}
		// A Bound PV is kept in Terminating by kubernetes.io/pv-protection: take the finalizers off.
		fin := []byte(`{"metadata":{"finalizers":null}}`)
		if _, err := pvs.Patch(ctx, cur.Name, types.MergePatchType, fin, metav1.PatchOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("remove the finalizers of PV %s: %w", cur.Name, err)
		}
		if _, err := pvs.Get(ctx, cur.Name, metav1.GetOptions{}); err == nil {
			p.again(pvc, time.Second) // not gone yet
			return nil
		} else if !apierrors.IsNotFound(err) {
			return err
		}
		return p.makeNew(ctx, pvc, &j)
	case err == nil:
		// A PV with another UID: the new one is already there.
		return p.finish(ctx, pvc, cur)
	}
	return p.makeNew(ctx, pvc, &j)
}

func (p *Provisioner) makeNew(ctx context.Context, pvc *corev1.PersistentVolumeClaim, j *journal) error {
	nv := j.PV.DeepCopy()
	nv.ResourceVersion, nv.UID = "", ""
	got, err := p.Client.CoreV1().PersistentVolumes().Create(ctx, nv, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		if got, err = p.Client.CoreV1().PersistentVolumes().Get(ctx, nv.Name, metav1.GetOptions{}); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("create PV %s: %w", nv.Name, err)
	}
	return p.finish(ctx, pvc, got)
}

func (p *Provisioner) finish(ctx context.Context, pvc *corev1.PersistentVolumeClaim, nv *corev1.PersistentVolume) error {
	p.Events.Eventf(pvc, corev1.EventTypeNormal, "MoveDone", "the volume is now on node %s; scale the workload up", nv.Annotations[api.AnnNode])
	return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveTo: nil, api.AnnMoveJournal: nil, api.AnnMoveState: stDone})
}

// cancel stops a move that has not begun to switch: the PV and the PVC lose every sign of it.
func (p *Provisioner) cancel(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume) error {
	if err := p.clearMove(ctx, pv.Name); err != nil {
		return err
	}
	p.Events.Eventf(pvc, corev1.EventTypeNormal, "MoveCancelled", "the move to %s was cancelled; the volume stays on node %s", pv.Annotations[api.AnnMoveTarget], pv.Annotations[api.AnnNode])
	return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveState: nil})
}

func (p *Provisioner) clearMove(ctx context.Context, pvName string) error {
	clear := map[string]any{api.AnnMoveTarget: nil, api.AnnMoveState: nil}
	for _, k := range agentSignals {
		clear[k] = nil
	}
	return p.patchPV(ctx, pvName, clear)
}

// rollback ends the rollback copy of an earlier move: at once when the caller confirms, or when
// rollbackTTL has passed since the move. The source agent then treats its old directory as an
// orphan (SPEC 6.5).
func (p *Provisioner) rollback(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, params class.Params) error {
	confirm := pvc.Annotations[api.AnnMoveConfirm] != ""
	if pv.Annotations[api.AnnMovedFrom] != "" {
		drop := confirm
		if at, err := time.Parse(time.RFC3339, pv.Annotations[api.AnnMovedAt]); err == nil {
			if left := at.Add(params.RollbackTTL).Sub(p.now()); left <= 0 {
				drop = true
			} else if !drop {
				p.again(pvc, left)
			}
		}
		// The agent of the new node finds the old PV's UID in moved-from to take over the incoming directory it holds. Until it has
		// (its ack is on the PV) moved-from stays, whatever confirm or the TTL say; the confirm stays on the PVC and is looked at again.
		if drop && pv.Annotations[api.AckKey(pv.Annotations[api.AnnNode])] == "" {
			p.again(pvc, 5*time.Second)
			return nil
		}
		if drop {
			if err := p.patchPV(ctx, pv.Name, map[string]any{api.AnnMovedFrom: nil, api.AnnMovedAt: nil}); err != nil {
				return err
			}
		}
	}
	if confirm {
		return p.patchPVC(ctx, pvc, map[string]any{api.AnnMoveConfirm: nil})
	}
	return nil
}

func (p *Provisioner) patchPV(ctx context.Context, name string, ann map[string]any) error {
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if _, err := p.Client.CoreV1().PersistentVolumes().Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("patch PV %s: %w", name, err)
	}
	return nil
}

func (p *Provisioner) patchPVC(ctx context.Context, pvc *corev1.PersistentVolumeClaim, ann map[string]any) error {
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if _, err := p.Client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Patch(ctx, pvc.Name, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("patch PVC %s/%s: %w", pvc.Namespace, pvc.Name, err)
	}
	return nil
}
