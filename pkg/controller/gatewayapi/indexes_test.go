package gatewayapi

import (
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestGatewayClassIndex(t *testing.T) {
	t.Parallel()

	gateway := &gatewayv1.Gateway{Spec: gatewayv1.GatewaySpec{GatewayClassName: "praxis"}}
	if got, want := gatewayClassKeys(asRaw(t, gateway)), []string{"praxis"}; !slices.Equal(got, want) {
		t.Errorf("class = %v, want %v", got, want)
	}
	if got := gatewayClassKeys(&corev1.Service{}); got != nil {
		t.Errorf("class of another kind = %v", got)
	}
}

func TestOwnerGatewayIndex(t *testing.T) {
	t.Parallel()

	owned := func(owner metav1.OwnerReference) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Name: "edge-praxis", Namespace: "infra", OwnerReferences: []metav1.OwnerReference{owner},
		}}
	}
	controller := true

	tests := []struct {
		name  string
		owner metav1.OwnerReference
		want  []string
	}{
		{
			name:  "controlled by a gateway",
			owner: metav1.OwnerReference{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: "edge", Controller: &controller},
			want:  []string{"edge"},
		},
		{
			name:  "controlled by a gateway of an older version",
			owner: metav1.OwnerReference{APIVersion: "gateway.networking.k8s.io/v1beta1", Kind: "Gateway", Name: "edge", Controller: &controller},
			want:  []string{"edge"},
		},
		{
			name:  "owned by a gateway that does not control it",
			owner: metav1.OwnerReference{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: "edge"},
		},
		{
			name:  "controlled by a proxy",
			owner: metav1.OwnerReference{APIVersion: "praxis.io/v1alpha1", Kind: "Proxy", Name: "edge", Controller: &controller},
		},
		{
			name:  "controlled by a gateway of another group",
			owner: metav1.OwnerReference{APIVersion: "example.net/v1", Kind: "Gateway", Name: "edge", Controller: &controller},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := ownerGatewayKeys(owned(tt.owner)); !slices.Equal(got, tt.want) {
				t.Errorf("ownerGatewayKeys() = %v, want %v", got, tt.want)
			}
		})
	}

	if got := ownerGatewayKeys(&appsv1.Deployment{}); got != nil {
		t.Errorf("owner of an object without one = %v", got)
	}
}
