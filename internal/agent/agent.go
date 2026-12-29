// Package agent makes the directory of every PV of the class on this node.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
	"github.com/zystem/xfsprovisioner/internal/volume"
	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

// Volumes is the part of volume.Store that the agent uses.
type Volumes interface {
	Scan() ([]volume.Info, error)
	EnsureWith(infos []volume.Info, sp volume.Spec) (volume.Result, []volume.Info, error)
	Applied(name string) (uint64, bool, error)
	UsageByProject(project uint32) (xfsquota.Usage, error)
	Remove(name, pvUID string) error
	PruneOlder(name string, cutoff time.Time) (int, error)
	Rename(from, to string) error
}

// minUnused is how long a volume must be unused on this node before files
// older than maxFileAge are removed from it (section 6.5).
const minUnused = class.MinOrphanTTL

// Agent reconciles the PVs of one class on one node.
type Agent struct {
	Node      string
	ClassName string
	// AlsoClasses are more classes that this agent serves. Their parameters
	// must be the same as those of ClassName (the program checks it).
	AlsoClasses []string
	Params      class.Params
	Client      kubernetes.Interface
	Volumes     Volumes
	Events      record.EventRecorder
	// FSSize is the size of the file system in bytes, for the percent form of
	// maxVolumeSize.
	FSSize func() uint64
	// FSFree is the free space of the file system in bytes; nil turns off the check of room
	// for the incoming directory of a move.
	FSFree func() uint64
	// DoorSA is the ServiceAccount ("namespace/name") of the agents: only a pod with it may
	// open the door. Empty means that the door lets nobody in.
	DoorSA string
	// PodsUsing returns the PVCs ("namespace/name") that a pod on this node
	// uses now. nil means unknown: nothing is then pruned and no unused time
	// is reported.
	PodsUsing func() (map[string]bool, error)
	// Push sends a directory to the door of the target node of a move (SPEC 6.9); nil means that this
	// agent cannot be the source of a move.
	Push func(ctx context.Context, req PushRequest) (string, error)
	// Background is the context of the runs of Push, which outlive a pass; nil means context.Background.
	Background context.Context
	Log        *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	orphanSince map[string]time.Time // directory name -> first seen without a PV
	keptSince   map[string]time.Time // directory name -> first seen kept as a rollback copy
	unusedSince map[string]time.Time // directory name -> first seen without a pod
	src         sourceState
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Agent) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// VolumeStat is what the metrics say about one volume.
type VolumeStat struct {
	Name, Namespace, PVC string
	Used, Limit, Inodes  uint64
	Requested            uint64
	Over                 bool
	// Unused is how long no pod on this node has used the volume (since the
	// agent first saw it, when it never saw a pod). -1: not known.
	Unused time.Duration
}

// Stats is the state after one pass.
type Stats struct {
	Volumes      []VolumeStat
	Orphans      int
	OldestOrphan time.Duration
	// Kept counts the rollback copies of volumes that moved away (a PV names
	// them in moved-from); they are not orphans. OldestKept is since this
	// agent first saw the oldest one, so it is a lower bound after a restart.
	Kept       int
	OldestKept time.Duration
	AppliedSum uint64 // sum of the limits, for the overcommit ratio
}

// Result of one pass.
type Result struct {
	Applied int
	Errors  []error
	Removed int // orphan directories removed
	Pruned  int // old files removed by maxFileAge
	Stats   Stats
}

func (a *Agent) serves(class string) bool {
	return class == a.ClassName || slices.Contains(a.AlsoClasses, class)
}

// Mine says whether a PV belongs to this add-on, is alive and is for this node:
// a PV pinned to another node is none of this agent's business.
func (a *Agent) Mine(pv *corev1.PersistentVolume) bool {
	if !a.serves(pv.Spec.StorageClassName) || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName {
		return false
	}
	if n := pv.Annotations[api.AnnNode]; n != "" && n != a.Node {
		return false
	}
	if pv.DeletionTimestamp != nil || pv.Status.Phase == corev1.VolumeReleased || pv.Status.Phase == corev1.VolumeFailed {
		return false
	}
	return pv.Spec.Local != nil
}

// SyncAll reconciles every PV in the list with one scan of the base directory.
// One failing PV does not stop the others.
func (a *Agent) SyncAll(ctx context.Context, pvs []*corev1.PersistentVolume) Result {
	var res Result
	infos, err := a.Volumes.Scan()
	if err != nil {
		res.Errors = append(res.Errors, fmt.Errorf("scan %s: %w", a.Params.BasePath, err))
		return res
	}
	requested := map[string]uint64{}
	for _, pv := range pvs {
		if !a.Mine(pv) {
			continue
		}
		var size uint64
		infos, size, err = a.syncOne(ctx, infos, pv)
		if err != nil {
			a.Events.Eventf(pv, corev1.EventTypeWarning, "VolumeFailed", "node %s: %v", a.Node, err)
			res.Errors = append(res.Errors, fmt.Errorf("%s: %w", pv.Name, err))
			continue
		}
		requested[filepath.Base(pv.Spec.Local.Path)] = size
		res.Applied++
	}
	// The incoming directories of the moves to this node (SPEC 5.5).
	for _, pv := range pvs {
		if !a.movingHere(pv) {
			continue
		}
		if infos, err = a.prepareIncoming(ctx, infos, pv); err != nil {
			a.Events.Eventf(pv, corev1.EventTypeWarning, "VolumeFailed", "node %s: incoming directory of a move: %v", a.Node, err)
			res.Errors = append(res.Errors, fmt.Errorf("%s: %w", pv.Name, err))
		}
	}
	var srcErrs []error
	infos, srcErrs = a.sourceSyncAll(ctx, infos, pvs)
	res.Errors = append(res.Errors, srcErrs...)
	res.Errors = append(res.Errors, a.cleanup(ctx, pvs, infos, requested, &res)...)
	return res
}

func (a *Agent) syncOne(ctx context.Context, infos []volume.Info, pv *corev1.PersistentVolume) ([]volume.Info, uint64, error) {
	dir, name := filepath.Split(pv.Spec.Local.Path)
	if filepath.Clean(dir) != a.Params.BasePath || name == "" {
		return infos, 0, fmt.Errorf("path %s is not directly under %s", pv.Spec.Local.Path, a.Params.BasePath)
	}
	size, err := a.wantedSize(ctx, pv, name)
	if err != nil {
		return infos, 0, err
	}
	// The directory of a volume that is moving away is renamed for the last pass (SPEC 5.5, step 3): nothing
	// makes a new empty one in its place. If the move ended without a switch, the directory goes back.
	if moved, ok := movedInfo(infos, name, string(pv.UID)); ok {
		// While a move has a target (copying, last pass, switching) the data is in the renamed directory.
		// Only a PV that no move holds any more (cancelled or failed, the provisioner cleared it) gets it back.
		if pv.Annotations[api.AnnMoveTarget] != "" {
			return infos, size, nil
		}
		if takenInfo(infos, name) {
			return infos, 0, fmt.Errorf("directory %s exists next to %s, which holds the data of this volume", name, moved.Name)
		}
		if err := a.Volumes.Rename(moved.Name, name); err != nil {
			return infos, 0, fmt.Errorf("put %s back: %w", moved.Name, err)
		}
		a.log().Info("the move ended without a switch: the directory is back", "volume", name)
		if infos, err = a.Volumes.Scan(); err != nil {
			return infos, 0, err
		}
	}
	sp := volume.Spec{
		Name: name, PVUID: string(pv.UID), Size: size,
		Mode: a.Params.Mode, UID: a.Params.UID, GID: a.Params.GID,
	}
	// A PV that replaced another by a move takes over the incoming directory that the move filled.
	if _, _, old, ok := api.ParseMovedFrom(pv.Annotations[api.AnnMovedFrom]); ok {
		sp.AdoptFrom = volume.IncomingMarker(old)
	}
	res, infos, err := a.Volumes.EnsureWith(infos, sp)
	if err != nil {
		return infos, 0, err
	}
	if res.LimitChanged && !res.Created {
		a.Events.Eventf(pv, corev1.EventTypeNormal, "LimitChanged", "node %s: limit is now %d bytes", a.Node, size)
	}
	return infos, size, a.ack(ctx, pv, size)
}

// wantedSize follows section 6.3: the annotation of the PVC, then the limit
// that is already set, then the annotation of the PV. A bad annotation never
// changes a limit; it is reported.
func (a *Agent) wantedSize(ctx context.Context, pv *corev1.PersistentVolume, dirName string) (uint64, error) {
	max := a.Params.MaxBytes(a.FSSize())
	fallback := func(why error) (uint64, error) {
		cur, exists, err := a.Volumes.Applied(dirName)
		if err != nil {
			return 0, err
		}
		if exists && cur > 0 {
			a.Events.Eventf(pv, corev1.EventTypeWarning, "SizeRefused", "node %s: %v; the limit stays %d bytes", a.Node, why, cur)
			return cur, nil
		}
		s, perr := volume.ParseSize(pv.Annotations[api.AnnSize], max)
		if perr != nil {
			return 0, fmt.Errorf("%v; and the PV annotation is bad: %w", why, perr)
		}
		return s, nil
	}
	ref := pv.Spec.ClaimRef
	if ref == nil {
		return fallback(errors.New("PV has no claimRef"))
	}
	pvc, err := a.Client.CoreV1().PersistentVolumeClaims(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && pvc.UID != ref.UID) {
		return fallback(errors.New("PVC not found"))
	}
	if err != nil {
		return 0, err
	}
	ann, ok := pvc.Annotations[api.AnnSize]
	if !ok {
		return fallback(fmt.Errorf("PVC has no %s annotation", api.AnnSize))
	}
	s, err := volume.ParseSize(ann, max)
	if err != nil {
		return fallback(err)
	}
	return s, nil
}

func (a *Agent) ack(ctx context.Context, pv *corev1.PersistentVolume, size uint64) error {
	key := api.AckKey(a.Node)
	val := strconv.FormatUint(size, 10)
	if pv.Annotations[key] == val {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{key: val}}})
	if err != nil {
		return err
	}
	_, err = a.Client.CoreV1().PersistentVolumes().Patch(ctx, pv.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil // deleted meanwhile
	}
	return err
}

// cleanup does the work of section 6.5 after the volumes are made: it removes
// directories whose PV is gone for orphanTTL, prunes old files of unused
// volumes when maxFileAge is set, and fills res.Stats.
func (a *Agent) cleanup(ctx context.Context, pvs []*corev1.PersistentVolume, infos []volume.Info,
	requested map[string]uint64, res *Result) []error {
	var errs []error
	now := a.now()
	byUID := map[string]*corev1.PersistentVolume{}
	for _, pv := range pvs {
		byUID[string(pv.UID)] = pv
	}
	if a.orphanSince == nil {
		a.orphanSince = map[string]time.Time{}
	}
	if a.unusedSince == nil {
		a.unusedSince = map[string]time.Time{}
	}
	if a.keptSince == nil {
		a.keptSince = map[string]time.Time{}
	}
	keptBy := a.rollbackCopies(pvs)
	seenKept := map[string]bool{}
	var pods map[string]bool
	podsKnown := false
	if a.PodsUsing != nil {
		var err error
		if pods, err = a.PodsUsing(); err != nil {
			errs = append(errs, fmt.Errorf("list pods: %w", err))
		} else {
			podsKnown = true
		}
	}

	seenOrphan := map[string]bool{}
	seenVol := map[string]bool{}
	for _, in := range infos {
		if in.PVUID == "" {
			continue // not ours: never touched
		}
		if uid, inc := volume.IncomingUID(in.PVUID); inc {
			// The directory that a move to this node is filling is not an orphan while the move runs.
			if old := byUID[uid]; old != nil && a.movingHere(old) {
				continue
			}
		}
		pv, ok := byUID[in.PVUID]
		if !ok && keptBy[in.PVUID] != "" {
			// The volume moved to another node and PV keptBy names this directory.
			seenKept[in.Name] = true
			since, had := a.keptSince[in.Name]
			if !had {
				a.keptSince[in.Name] = now
				since = now
				a.log().Info("keeping a rollback copy of a moved volume", "directory", in.Name, "pv", keptBy[in.PVUID])
			}
			res.Stats.Kept++
			res.Stats.OldestKept = max(res.Stats.OldestKept, now.Sub(since))
			continue
		}
		if !ok {
			seenOrphan[in.Name] = true
			since, had := a.orphanSince[in.Name]
			if !had {
				a.orphanSince[in.Name] = now
				since = now
			}
			age := now.Sub(since)
			res.Stats.Orphans++
			res.Stats.OldestOrphan = max(res.Stats.OldestOrphan, age)
			if age >= a.Params.OrphanTTL {
				if err := a.removeOrphan(ctx, in); err != nil {
					errs = append(errs, fmt.Errorf("orphan %s: %w", in.Name, err))
				} else {
					res.Removed++
					delete(a.orphanSince, in.Name)
					seenOrphan[in.Name] = false
					res.Stats.Orphans--
				}
			}
			continue
		}
		if !a.Mine(pv) {
			continue
		}
		seenVol[in.Name] = true
		vs := VolumeStat{Name: in.Name, Requested: requested[in.Name], Unused: -1}
		if ref := pv.Spec.ClaimRef; ref != nil {
			vs.Namespace, vs.PVC = ref.Namespace, ref.Name
			if podsKnown {
				if pods[ref.Namespace+"/"+ref.Name] {
					delete(a.unusedSince, in.Name)
					vs.Unused = 0
				} else {
					since, had := a.unusedSince[in.Name]
					if !had {
						a.unusedSince[in.Name] = now
						since = now
					}
					vs.Unused = now.Sub(since)
				}
			}
		}
		if in.Project >= volume.ProjectMin {
			u, err := a.Volumes.UsageByProject(in.Project)
			if err != nil {
				errs = append(errs, fmt.Errorf("usage %s: %w", in.Name, err))
			} else {
				vs.Used, vs.Limit, vs.Inodes = u.UsedBytes, u.HardBytes, u.UsedInodes
				vs.Over = u.HardBytes > 0 && u.UsedBytes > u.HardBytes
				res.Stats.AppliedSum += u.HardBytes
			}
		}
		if a.Params.MaxFileAge > 0 && podsKnown && vs.Unused >= minUnused && !strings.HasSuffix(in.Name, volume.MovedSuffix) {
			n, err := a.Volumes.PruneOlder(in.Name, now.Add(-a.Params.MaxFileAge))
			res.Pruned += n
			if n > 0 {
				a.log().Info("removed old files", "volume", in.Name, "files", n, "olderThan", a.Params.MaxFileAge)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("prune %s: %w", in.Name, err))
			}
		}
		res.Stats.Volumes = append(res.Stats.Volumes, vs)
	}
	for k := range a.orphanSince {
		if !seenOrphan[k] {
			delete(a.orphanSince, k)
		}
	}
	for k := range a.keptSince {
		if !seenKept[k] {
			delete(a.keptSince, k)
		}
	}
	for k := range a.unusedSince {
		if !seenVol[k] {
			delete(a.unusedSince, k)
		}
	}
	return errs
}

// rollbackCopies maps the old PV UID to the name of the PV that keeps the
// directory with that UID on this node: a PV of this add-on whose moved-from
// is "<this node>:<directory>:<old UID>".
func (a *Agent) rollbackCopies(pvs []*corev1.PersistentVolume) map[string]string {
	out := map[string]string{}
	for _, pv := range pvs {
		if holder, uid := a.keeps(pv); holder != "" {
			out[uid] = holder
		}
	}
	return out
}

func (a *Agent) keeps(pv *corev1.PersistentVolume) (holder, uid string) {
	// Only the classes this agent serves, as in Mine, movingHere and movingAway.
	if !a.serves(pv.Spec.StorageClassName) || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName {
		return "", ""
	}
	node, _, uid, ok := api.ParseMovedFrom(pv.Annotations[api.AnnMovedFrom])
	if !ok || node != a.Node {
		return "", ""
	}
	return pv.Name, uid
}

// removeOrphan asks the API server itself (not the cache) whether a PV with
// the directory's UID exists, then removes the directory.
func (a *Agent) removeOrphan(ctx context.Context, in volume.Info) error {
	list, err := a.Client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list PVs: %w", err)
	}
	incoming, isIncoming := volume.IncomingUID(in.PVUID)
	for _, pv := range list.Items {
		if isIncoming {
			if string(pv.UID) == incoming && a.movingHere(&pv) {
				return fmt.Errorf("PV %s is being moved here; the cache was behind", pv.Name)
			}
			continue
		}
		if string(pv.UID) == in.PVUID {
			return fmt.Errorf("PV %s still exists; the cache was behind", pv.Name)
		}
		if holder, uid := a.keeps(&pv); holder != "" && uid == in.PVUID {
			return fmt.Errorf("PV %s keeps the directory as a rollback copy; the cache was behind", holder)
		}
	}
	if err := a.Volumes.Remove(in.Name, in.PVUID); err != nil {
		return err
	}
	a.log().Info("removed orphan directory", "volume", in.Name, "pvUID", in.PVUID)
	return nil
}
