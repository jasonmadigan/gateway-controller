package gatewayapi

import (
	"testing"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestDecode(t *testing.T) {
	t.Parallel()

	t.Run("knows every field of an object its types cover", func(t *testing.T) {
		t.Parallel()

		gateway, err := decode[gatewayv1.Gateway](asRaw(t, testGateway()))
		if err != nil {
			t.Fatalf("decode() error = %v", err)
		}
		if gateway.Name != testGatewayKey.Name || len(gateway.Spec.Listeners) != 1 {
			t.Errorf("decoded %+v, want the test gateway", gateway)
		}
	})

	t.Run("fails on a value its type cannot hold", func(t *testing.T) {
		t.Parallel()

		obj := asRaw(t, testGateway())
		setField(t, obj.Object, "spec.listeners", "http")

		if _, err := decode[gatewayv1.Gateway](obj); err == nil {
			t.Error("decode() of listeners that are not a list succeeded")
		}
	})
}
