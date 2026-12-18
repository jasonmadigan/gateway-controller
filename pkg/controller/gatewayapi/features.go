package gatewayapi

import (
	"slices"

	"sigs.k8s.io/gateway-api/pkg/features"
)

// the one list of what the layer supports. gatewayclass status publishes it
// in this order, which the api requires to be ascending by name, and the
// conformance suite takes it as --supported-features.
//
// an extended feature is listed only once the v1.7.0 suite passes its tests.
var supportedFeatures = []features.FeatureName{
	features.SupportGateway,
	features.SupportGatewayPort8080,
}

func SupportedFeatures() []features.FeatureName {
	return slices.Clone(supportedFeatures)
}
