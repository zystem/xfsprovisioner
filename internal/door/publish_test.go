package door

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/zystem/xfsprovisioner/internal/api"
)

func TestPublishAndLookup(t *testing.T) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2"}, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
		{Type: corev1.NodeHostName, Address: "n2"}, {Type: corev1.NodeInternalIP, Address: "10.0.0.2"}}}}
	cs := fake.NewClientset(n)
	ctx := context.Background()
	if _, _, err := Lookup(ctx, cs, "n2"); err == nil {
		t.Fatal("a node with no door was found")
	}
	if err := Publish(ctx, cs, "n2", "abcd", 8443); err != nil {
		t.Fatal(err)
	}
	addr, fp, err := Lookup(ctx, cs, "n2")
	if err != nil || addr != "10.0.0.2:8443" || fp != "abcd" {
		t.Fatalf("lookup: %q %q %v", addr, fp, err)
	}
	before := len(cs.Actions())
	if err := Publish(ctx, cs, "n2", "abcd", 8443); err != nil {
		t.Fatal(err)
	}
	for _, a := range cs.Actions()[before:] {
		if a.GetVerb() == "patch" {
			t.Fatal("the same values were patched again")
		}
	}
	if err := Publish(ctx, cs, "n2", "ef01", 9000); err != nil {
		t.Fatal(err)
	}
	got, _ := cs.CoreV1().Nodes().Get(ctx, "n2", metav1.GetOptions{})
	if got.Annotations[api.AnnDoorFingerprint] != "ef01" || got.Annotations[api.AnnDoorPort] != "9000" {
		t.Fatalf("annotations: %v", got.Annotations)
	}
	if err := Publish(ctx, cs, "none", "x", 1); err == nil {
		t.Error("a missing node is an error")
	}
	if _, _, err := Lookup(ctx, cs, "none"); err == nil {
		t.Error("a missing node is an error")
	}
	noIP := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n3", Annotations: map[string]string{api.AnnDoorFingerprint: "a", api.AnnDoorPort: "1"}}}
	cs2 := fake.NewClientset(noIP)
	if _, _, err := Lookup(ctx, cs2, "n3"); err == nil {
		t.Error("a node without an address")
	}
}
