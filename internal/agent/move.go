package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/door"
	"github.com/zystem/xfsprovisioner/internal/volume"
)

// The target node of a move (SPEC 5.5, 6.9): this agent makes the incoming directory with the
// limit of the volume, says so on the PV, and lets the agent of the source node write into it
// through the door. When the provisioner has replaced the PV, syncOne adopts the directory.

// movingHere says whether pv is a volume that is being moved to this node: the provisioner accepted
// the move (move-target) and has not switched yet.
func (a *Agent) movingHere(pv *corev1.PersistentVolume) bool {
	// Only the classes this agent serves: a PV of another class (another installation, with another
	// base path, in the same cluster) is none of its business, as in Mine.
	if !a.serves(pv.Spec.StorageClassName) || pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName || pv.DeletionTimestamp != nil || pv.Spec.Local == nil {
		return false
	}
	if pv.Annotations[api.AnnMoveTarget] != a.Node || pv.Annotations[api.AnnNode] == a.Node || pv.Annotations[api.AnnNode] == "" {
		return false
	}
	switch pv.Annotations[api.AnnMoveState] {
	case "copying", "ready-to-stop", "final-copy":
		return true
	}
	return false
}

// prepareIncoming makes the incoming directory of a move. A failure that will not mend itself
// (no room, a directory of another PV) is written on the PV as move-error, which fails the move.
func (a *Agent) prepareIncoming(ctx context.Context, infos []volume.Info, pv *corev1.PersistentVolume) ([]volume.Info, error) {
	dir, name := filepath.Split(pv.Spec.Local.Path)
	if filepath.Clean(dir) != a.Params.BasePath || name == "" {
		return infos, a.moveFailed(ctx, pv, fmt.Errorf("path %s is not directly under %s", pv.Spec.Local.Path, a.Params.BasePath))
	}
	size, err := a.wantedSize(ctx, pv, name)
	if err != nil {
		return infos, err // may be transient (API): no verdict
	}
	exists := false
	for _, i := range infos {
		exists = exists || i.Name == name
	}
	// The incoming directory of an earlier move that was cancelled belongs to the PV as it was then. When a
	// move to another node replaced the PV since, that directory is a stale partial copy: no PV can adopt it
	// and it would refuse every later move to this node until orphanTTL. It is removed and made again.
	for _, i := range infos {
		if i.Name != name {
			continue
		}
		if old, ok := volume.IncomingUID(i.PVUID); ok && old != string(pv.UID) {
			if err := a.removeOrphan(ctx, i); err != nil {
				return infos, err // may be a stale cache: no verdict, try again
			}
			a.log().Info("removed the stale incoming directory of a cancelled move", "volume", name, "oldPVUID", old)
			kept := make([]volume.Info, 0, len(infos))
			for _, j := range infos {
				if j.Name != name {
					kept = append(kept, j)
				}
			}
			infos, exists = kept, false
		}
		break
	}
	if !exists && a.FSFree != nil {
		if free := a.FSFree(); free < size {
			return infos, a.moveFailed(ctx, pv, fmt.Errorf("not enough free space: the volume has a limit of %d bytes and the file system has %d free", size, free))
		}
	}
	_, infos, err = a.Volumes.EnsureWith(infos, volume.Spec{
		Name: name, PVUID: volume.IncomingMarker(string(pv.UID)), Size: size,
		Mode: a.Params.Mode, UID: a.Params.UID, GID: a.Params.GID,
	})
	if err != nil {
		return infos, a.moveFailed(ctx, pv, err)
	}
	if pv.Annotations[api.AnnMoveIncoming] == a.Node {
		return infos, nil
	}
	return infos, a.patchPV(ctx, pv.Name, map[string]string{api.AnnMoveIncoming: a.Node})
}

// moveFailed writes the reason on the PV once and returns it as an error too.
func (a *Agent) moveFailed(ctx context.Context, pv *corev1.PersistentVolume, why error) error {
	msg := fmt.Sprintf("node %s: %v", a.Node, why)
	if pv.Annotations[api.AnnMoveError] != msg {
		if err := a.patchPV(ctx, pv.Name, map[string]string{api.AnnMoveError: msg}); err != nil {
			return errors.Join(why, err)
		}
	}
	return why
}

func (a *Agent) patchPV(ctx context.Context, name string, ann map[string]string) error {
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	_, err := a.Client.CoreV1().PersistentVolumes().Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// AuthorizeMove is the policy of the door: it lets the agent of the source node write into the
// incoming directory of one volume, while the move of that volume to this node runs.
func (a *Agent) AuthorizeMove(ctx context.Context, req door.Request) (door.Session, error) {
	if a.DoorSA == "" || req.ServiceAccount != a.DoorSA {
		return door.Session{}, fmt.Errorf("the ServiceAccount %q is not %q", req.ServiceAccount, a.DoorSA)
	}
	if req.Volume == "" || strings.ContainsAny(req.Volume, "/ ") {
		return door.Session{}, errors.New("no volume named")
	}
	// The API server, not the cache: this is a rare call and a stale answer would open the door.
	pv, err := a.Client.CoreV1().PersistentVolumes().Get(ctx, req.Volume, metav1.GetOptions{})
	if err != nil {
		return door.Session{}, fmt.Errorf("volume %s: %w", req.Volume, err)
	}
	if !a.movingHere(pv) {
		return door.Session{}, fmt.Errorf("volume %s is not being moved to node %s", req.Volume, a.Node)
	}
	if src := pv.Annotations[api.AnnNode]; req.Node != src {
		return door.Session{}, fmt.Errorf("the sender is on node %s, the volume is on node %s", req.Node, src)
	}
	if pv.Annotations[api.AnnMoveIncoming] != a.Node {
		return door.Session{}, fmt.Errorf("the incoming directory of volume %s is not ready", req.Volume)
	}
	return door.Session{Path: pv.Spec.Local.Path}, nil
}
