package door

import (
	"context"
	"strings"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func reviewerWith(status authv1.TokenReviewStatus) (KubeReviewer, *authv1.TokenReview) {
	cs := fake.NewClientset()
	var seen authv1.TokenReview
	cs.PrependReactor("create", "tokenreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
		seen = *a.(ktesting.CreateAction).GetObject().(*authv1.TokenReview)
		out := seen.DeepCopy()
		out.Status = status
		return true, out, nil
	})
	return KubeReviewer{Client: cs, Audience: "xfsprovisioner-move"}, &seen
}

func TestKubeReviewer(t *testing.T) {
	good := authv1.TokenReviewStatus{
		Authenticated: true, Audiences: []string{"xfsprovisioner-move"},
		User: authv1.UserInfo{Username: "system:serviceaccount:xfsprovisioner:xfsprovisioner-agent",
			Extra: map[string]authv1.ExtraValue{extraNode: {"worker-1"}, extraPod: {"agent-abc"}}},
	}
	r, seen := reviewerWith(good)
	id, err := r.Review(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if id.Node != "worker-1" || id.Pod != "agent-abc" || id.ServiceAccount != "xfsprovisioner/xfsprovisioner-agent" {
		t.Fatalf("identity: %+v", id)
	}
	if seen.Spec.Token != "tok" || len(seen.Spec.Audiences) != 1 || seen.Spec.Audiences[0] != "xfsprovisioner-move" {
		t.Fatalf("the review asked: %+v", seen.Spec)
	}

	bad := map[string]func(*authv1.TokenReviewStatus){
		"not authenticated": func(s *authv1.TokenReviewStatus) { s.Authenticated = false; s.Error = "expired" },
		"other audience":    func(s *authv1.TokenReviewStatus) { s.Audiences = []string{"other"} },
		"no node":           func(s *authv1.TokenReviewStatus) { delete(s.User.Extra, extraNode) },
		"two nodes":         func(s *authv1.TokenReviewStatus) { s.User.Extra[extraNode] = authv1.ExtraValue{"a", "b"} },
		"empty node":        func(s *authv1.TokenReviewStatus) { s.User.Extra[extraNode] = authv1.ExtraValue{""} },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			st := *good.DeepCopy()
			mut(&st)
			r, _ := reviewerWith(st)
			if _, err := r.Review(context.Background(), "tok"); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := r.Review(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty token: %v", err)
	}
}
