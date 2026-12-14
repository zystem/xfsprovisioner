package door

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	extraNode = "authentication.kubernetes.io/node-name"
	extraPod  = "authentication.kubernetes.io/pod-name"
)

// KubeReviewer asks the API server with a TokenReview (the agent needs "create" on
// tokenreviews). Audience is the one the projected token was made for.
type KubeReviewer struct {
	Client   kubernetes.Interface
	Audience string
}

// Review accepts a token only when the API server authenticates it for Audience
// and the answer names the node of the pod that holds the token (the claim exists
// from the node binding of ServiceAccount tokens, Kubernetes 1.30+, checked on 1.37.1).
func (k KubeReviewer) Review(ctx context.Context, token string) (Identity, error) {
	if token == "" {
		return Identity{}, errors.New("empty token")
	}
	tr, err := k.Client.AuthenticationV1().TokenReviews().Create(ctx, &authv1.TokenReview{
		Spec: authv1.TokenReviewSpec{Token: token, Audiences: []string{k.Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return Identity{}, fmt.Errorf("token review: %w", err)
	}
	if !tr.Status.Authenticated {
		return Identity{}, fmt.Errorf("token not authenticated: %s", tr.Status.Error)
	}
	if !slices.Contains(tr.Status.Audiences, k.Audience) {
		return Identity{}, fmt.Errorf("token is not for the audience %q", k.Audience)
	}
	nodes := tr.Status.User.Extra[extraNode]
	if len(nodes) != 1 || nodes[0] == "" {
		return Identity{}, errors.New("the token carries no node name")
	}
	id := Identity{Node: nodes[0]}
	if pods := tr.Status.User.Extra[extraPod]; len(pods) == 1 {
		id.Pod = pods[0]
	}
	if rest, ok := strings.CutPrefix(tr.Status.User.Username, "system:serviceaccount:"); ok {
		id.ServiceAccount = strings.Replace(rest, ":", "/", 1)
	}
	return id, nil
}
