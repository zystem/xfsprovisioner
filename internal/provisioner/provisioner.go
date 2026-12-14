// Package provisioner turns PVCs of the class into PVs and removes released PVs.
package provisioner

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
	"github.com/zystem/xfsprovisioner/internal/observe"
	"github.com/zystem/xfsprovisioner/internal/provision"
	"github.com/zystem/xfsprovisioner/internal/volume"
)

// Provisioner holds what the two sync functions need.
type Provisioner struct {
	Client kubernetes.Interface
	Events record.EventRecorder
	// Classes finds a StorageClass by name (a lister in the program).
	Classes func(name string) (*storagev1.StorageClass, error)
	// Poll is the time between looks at the acks. Default 500 ms.
	Poll time.Duration
	// Metrics may be nil.
	Metrics *observe.Provisioner
	// EnableMove turns on the move of a volume to another node (SPEC 5.5). Off by default.
	EnableMove bool
	// Requeue asks for the PVC key ("pvc/<namespace>/<name>") to be synced again after a time;
	// may be nil. Now is the clock; nil means time.Now.
	Requeue func(key string, after time.Duration)
	Now     func() time.Time
}

func (p *Provisioner) count(result string) {
	if p.Metrics != nil {
		p.Metrics.Provision.WithLabelValues(result).Inc()
	}
}

func parseSize(s string) (uint64, error) { return volume.ParseSize(s, 0) }

// SyncPVC creates the PV of a PVC that has none. A PVC that cannot be served
// gets a Warning Event and no retry: the next change of the PVC syncs again.
func (p *Provisioner) SyncPVC(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	if pvc.DeletionTimestamp != nil || pvc.Spec.VolumeName != "" || pvc.Spec.StorageClassName == nil {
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
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "ProvisioningFailed", "StorageClass %s: %v", sc.Name, err)
		p.count("refused")
		return nil
	}
	// WaitForFirstConsumer pins the volume to the node the scheduler chose;
	// Immediate makes a floating volume that every ready node serves.
	pinned := sc.VolumeBindingMode != nil && *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
	if err := provision.Check(pvc, params, pinned); err != nil {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "ProvisioningFailed", "%v", err)
		p.count("refused")
		return nil
	}
	var pin *provision.Pin
	if pinned {
		node := pvc.Annotations[api.AnnSelectedNode]
		if node == "" {
			return nil // the scheduler has not chosen yet; the PVC changes when it does
		}
		var ok bool
		if pin, ok = p.pinTo(ctx, pvc, node); !ok {
			return nil
		}
	}
	pv, err := provision.NewPV(pvc, &sc.ObjectMeta, params, pin)
	if err != nil {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "ProvisioningFailed", "%v", err)
		p.count("refused")
		return nil
	}
	_, err = p.Client.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{})
	switch {
	case apierrors.IsAlreadyExists(err):
		old, gerr := p.Client.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{})
		if gerr != nil {
			p.count("error")
			return gerr
		}
		if old.Spec.ClaimRef == nil || old.Spec.ClaimRef.UID != pvc.UID {
			p.count("error")
			return fmt.Errorf("PV %s exists and belongs to another claim", pv.Name)
		}
		return nil // made on an earlier pass
	case err != nil:
		p.count("error")
		return fmt.Errorf("create PV %s: %w", pv.Name, err)
	}
	p.count("created")
	p.Events.Eventf(pvc, corev1.EventTypeNormal, "Provisioning", "created PV %s", pv.Name)
	p.waitForAcks(ctx, pvc, pv.Name, params.AckWait)
	return nil
}

// pinTo checks the node that the scheduler chose. A node that is gone or not
// ready cannot give out a volume: the PVC loses the scheduler's annotation, so
// that the scheduler chooses again, and the Event says why.
func (p *Provisioner) pinTo(ctx context.Context, pvc *corev1.PersistentVolumeClaim, node string) (*provision.Pin, bool) {
	n, err := p.Client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	why := ""
	switch {
	case apierrors.IsNotFound(err):
		why = "does not exist"
	case err != nil:
		p.count("error")
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "ProvisioningFailed", "read node %s: %v", node, err)
		return nil, false
	case n.Labels[api.LabelReady] != "true":
		why = "is not ready for volumes (label " + api.LabelReady + " is not true)"
	}
	if why != "" {
		p.Events.Eventf(pvc, corev1.EventTypeWarning, "NodeNotReady", "node %s %s; the scheduler will choose another node", node, why)
		p.count("rescheduled")
		patch := []byte(`{"metadata":{"annotations":{"` + api.AnnSelectedNode + `":null}}}`)
		_, perr := p.Client.CoreV1().PersistentVolumeClaims(pvc.Namespace).Patch(ctx, pvc.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		if perr != nil && !apierrors.IsNotFound(perr) {
			p.Events.Eventf(pvc, corev1.EventTypeWarning, "ProvisioningFailed", "clear the selected node: %v", perr)
		}
		return nil, false
	}
	host := n.Labels[api.LabelHostname]
	if host == "" {
		host = n.Name
	}
	return &provision.Pin{Node: n.Name, Hostname: host}, true
}

// waitForAcks gives the agents a short time to make the directory before the
// first pod starts. It is never an error (section 5.1, step 4).
func (p *Provisioner) waitForAcks(ctx context.Context, pvc *corev1.PersistentVolumeClaim, pvName string, max time.Duration) {
	if max <= 0 {
		return
	}
	poll := p.Poll
	if poll == 0 {
		poll = 500 * time.Millisecond
	}
	start := time.Now()
	deadline := start.Add(max)
	var missing []string
	defer func() {
		if p.Metrics != nil {
			p.Metrics.AckWait.Observe(time.Since(start).Seconds())
			p.Metrics.AckMissing.Add(float64(len(missing)))
		}
	}()
	for {
		missing = p.missingAcks(ctx, pvName)
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
	p.Events.Eventf(pvc, corev1.EventTypeWarning, "AckMissing", "no acknowledgement for PV %s from nodes %v after %s; kubelet retries cover a late agent", pvName, missing, max)
}

func (p *Provisioner) missingAcks(ctx context.Context, pvName string) []string {
	nodes, err := p.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: api.LabelReady + "=true"})
	if err != nil {
		return nil
	}
	pv, err := p.Client.CoreV1().PersistentVolumes().Get(ctx, pvName, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	var missing []string
	if node := pv.Annotations[api.AnnNode]; node != "" {
		// A pinned volume has one agent that matters.
		if _, ok := pv.Annotations[api.AckKey(node)]; !ok {
			missing = append(missing, node)
		}
		return missing
	}
	for _, n := range nodes.Items {
		if _, ok := pv.Annotations[api.AckKey(n.Name)]; !ok {
			missing = append(missing, n.Name)
		}
	}
	return missing
}

// SyncPV deletes a PV of this add-on after its claim is gone (reclaim policy
// Delete). The directory is not touched: the agents remove it after orphanTTL.
func (p *Provisioner) SyncPV(ctx context.Context, pv *corev1.PersistentVolume) error {
	if pv.Annotations[api.AnnProvisionedBy] != api.ProvisionerName {
		return nil
	}
	if pv.Status.Phase != corev1.VolumeReleased || pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
		return nil
	}
	err := p.Client.CoreV1().PersistentVolumes().Delete(ctx, pv.Name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete PV %s: %w", pv.Name, err)
	}
	return nil
}
