package nodelabel

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSet(t *testing.T) {
	c := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"other": "x"}}})
	s := Setter{Client: c, Node: "n1", Key: "xfsprovisioner.example/ready"}
	ctx := context.Background()
	steps := []struct {
		ready   bool
		changed bool
		want    string
	}{{true, true, "true"}, {true, false, "true"}, {false, true, "false"}, {false, false, "false"}, {true, true, "true"}}
	for i, st := range steps {
		ch, err := s.Set(ctx, st.ready)
		if err != nil || ch != st.changed {
			t.Fatalf("step %d: changed=%v err=%v", i, ch, err)
		}
		n, _ := c.CoreV1().Nodes().Get(ctx, "n1", metav1.GetOptions{})
		if n.Labels[s.Key] != st.want || n.Labels["other"] != "x" {
			t.Fatalf("step %d: labels %v", i, n.Labels)
		}
	}
}

func TestMissingNode(t *testing.T) {
	s := Setter{Client: fake.NewSimpleClientset(), Node: "nope", Key: "k"}
	if _, err := s.Set(context.Background(), true); err == nil {
		t.Error("no error for a missing node")
	}
}
