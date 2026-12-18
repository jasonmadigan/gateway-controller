package main

import "testing"

func TestGatewayAPIOptions(t *testing.T) {
	const image = "mirror.example/praxis@sha256:mirrored"

	if got := gatewayAPIOptions(image).ProxyImage; got != image {
		t.Errorf("gateway image = %q, want %q, the image resolved for --praxis-image", got, image)
	}
}
