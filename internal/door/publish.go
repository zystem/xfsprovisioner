package door

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/zystem/xfsprovisioner/internal/api"
)

// Audience is the audience of the projected ServiceAccount token that opens the door.
const Audience = "xfsprovisioner-move"

// Publish writes the fingerprint and the port of the door on the Node of this agent, so that the
// agent of another node can find and pin it. It patches only when the values differ.
func Publish(ctx context.Context, cs kubernetes.Interface, node, fingerprint string, port int) error {
	n, err := cs.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node %s: %w", node, err)
	}
	p := strconv.Itoa(port)
	if n.Annotations[api.AnnDoorFingerprint] == fingerprint && n.Annotations[api.AnnDoorPort] == p {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		api.AnnDoorFingerprint: fingerprint, api.AnnDoorPort: p}}})
	if _, err := cs.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("patch node %s: %w", node, err)
	}
	return nil
}

// Lookup finds the door of a node: the address (the internal IP and the port) and the fingerprint.
func Lookup(ctx context.Context, cs kubernetes.Interface, node string) (addr, fingerprint string, err error) {
	n, err := cs.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("get node %s: %w", node, err)
	}
	fingerprint, port := n.Annotations[api.AnnDoorFingerprint], n.Annotations[api.AnnDoorPort]
	if fingerprint == "" || port == "" {
		return "", "", fmt.Errorf("node %s has no door (annotations %s and %s): its agent runs without --door-addr", node, api.AnnDoorFingerprint, api.AnnDoorPort)
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP && a.Address != "" {
			return net.JoinHostPort(a.Address, port), fingerprint, nil
		}
	}
	return "", "", fmt.Errorf("node %s has no internal IP", node)
}
