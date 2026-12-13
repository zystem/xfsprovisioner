// Package provision decides whether a PVC can be served and builds its PV.
package provision

import (
	"fmt"
	"path/filepath"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zystem/xfsprovisioner/internal/api"
	"github.com/zystem/xfsprovisioner/internal/class"
	"github.com/zystem/xfsprovisioner/internal/volume"
)

// PVName is the name of the PV of a PVC.
func PVName(pvc *corev1.PersistentVolumeClaim) string { return "pvc-" + string(pvc.UID) }

// InitialSize is the size at provisioning: the annotation of the PVC, or the
// request when there is none. The agent then follows the annotation.
func InitialSize(pvc *corev1.PersistentVolumeClaim, p class.Params) (uint64, error) {
	max := p.MaxVolumeSize // a percent of the disk is checked by the agent
	if a, ok := pvc.Annotations[api.AnnSize]; ok {
		return volume.ParseSize(a, max)
	}
	req, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	if !ok {
		return 0, fmt.Errorf("no annotation %s and no storage request", api.AnnSize)
	}
	return volume.ParseSize(req.String(), max)
}

// Check says why a PVC cannot be served, or returns nil. A pinned volume
// (a class with WaitForFirstConsumer) lives on one node, so ReadWriteOnce is
// true for it: several pods on that node may share it. A floating volume has a
// different directory on every node, so only ReadWriteOncePod is honest.
func Check(pvc *corev1.PersistentVolumeClaim, p class.Params, pinned bool) error {
	am := pvc.Spec.AccessModes
	switch {
	case len(am) == 1 && am[0] == corev1.ReadWriteOncePod:
	case pinned && len(am) == 1 && am[0] == corev1.ReadWriteOnce:
	case pinned:
		return fmt.Errorf("access mode must be exactly ReadWriteOnce or ReadWriteOncePod, got %v", am)
	default:
		return fmt.Errorf("access mode must be exactly ReadWriteOncePod (ReadWriteOnce only in a class with WaitForFirstConsumer), got %v", am)
	}
	if vm := pvc.Spec.VolumeMode; vm != nil && *vm != corev1.PersistentVolumeFilesystem {
		return fmt.Errorf("volumeMode must be Filesystem")
	}
	if _, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; !ok {
		return fmt.Errorf("the PVC has no storage request")
	}
	if _, err := InitialSize(pvc, p); err != nil {
		return err
	}
	_, err := volume.DirName(pvc.Namespace, pvc.Name, string(pvc.UID))
	return err
}

// Pin says which node a PV belongs to. nil means a floating volume.
type Pin struct {
	Node     string // the name of the node, for the agent
	Hostname string // the value of its kubernetes.io/hostname label
}

// NewPV builds the PV of section 5.1. The PV is bound to the PVC at once. With
// a pin the PV can be used only on that node and only while it is ready.
func NewPV(pvc *corev1.PersistentVolumeClaim, sc *metav1.ObjectMeta, p class.Params, pin *Pin) (*corev1.PersistentVolume, error) {
	if err := Check(pvc, p, pin != nil); err != nil {
		return nil, err
	}
	size, _ := InitialSize(pvc, p)
	// The PV must be at least as big as the request, or the PV controller will
	// not bind it. The capacity is informational; the limit is the annotation.
	capacity := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	dir, _ := volume.DirName(pvc.Namespace, pvc.Name, string(pvc.UID))
	fsMode := corev1.PersistentVolumeFilesystem
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: PVName(pvc),
			Annotations: map[string]string{
				api.AnnProvisionedBy: api.ProvisionerName,
				api.AnnSize:          strconv.FormatUint(size, 10),
			},
		},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:                      corev1.ResourceList{corev1.ResourceStorage: capacity},
			AccessModes:                   []corev1.PersistentVolumeAccessMode{pvc.Spec.AccessModes[0]}, // the PV must offer what the claim asks
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			StorageClassName:              sc.Name,
			VolumeMode:                    &fsMode,
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				Local: &corev1.LocalVolumeSource{Path: filepath.Join(p.BasePath, dir)},
			},
			ClaimRef: &corev1.ObjectReference{
				Kind: "PersistentVolumeClaim", APIVersion: "v1",
				Namespace: pvc.Namespace, Name: pvc.Name, UID: pvc.UID,
			},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key: api.LabelReady, Operator: corev1.NodeSelectorOpIn, Values: []string{"true"},
				}}}},
			}},
		},
	}
	if pin != nil {
		pv.Annotations[api.AnnNode] = pin.Node
		term := &pv.Spec.NodeAffinity.Required.NodeSelectorTerms[0]
		term.MatchExpressions = append(term.MatchExpressions, corev1.NodeSelectorRequirement{
			Key: api.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{pin.Hostname},
		})
	}
	return pv, nil
}
