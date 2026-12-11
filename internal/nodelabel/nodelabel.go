// Package nodelabel keeps the "ready" label of one node true to the preflight.
package nodelabel

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// Setter reads and patches one node.
type Setter struct {
	Client kubernetes.Interface
	Node   string
	Key    string
}

// Set makes the label "true" or "false". It patches only when the value
// differs, and reports whether it did.
func (s Setter) Set(ctx context.Context, ready bool) (changed bool, err error) {
	want := "false"
	if ready {
		want = "true"
	}
	n, err := s.Client.CoreV1().Nodes().Get(ctx, s.Node, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("get node %s: %w", s.Node, err)
	}
	if n.Labels[s.Key] == want {
		return false, nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"labels": map[string]string{s.Key: want}}})
	if err != nil {
		return false, err
	}
	if _, err := s.Client.CoreV1().Nodes().Patch(ctx, s.Node, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return false, fmt.Errorf("patch node %s: %w", s.Node, err)
	}
	return true, nil
}
