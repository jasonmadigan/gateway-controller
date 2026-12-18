package gatewayapi

import (
	"slices"
	"testing"

	"sigs.k8s.io/gateway-api/pkg/features"
)

// status.supportedFeatures is a list map keyed by name: ascending by name,
// no repeats, at most 64 entries.
func TestSupportedFeaturesFitTheStatusField(t *testing.T) {
	t.Parallel()

	got := SupportedFeatures()
	if len(got) > 64 {
		t.Errorf("%d supported features, the status field holds 64", len(got))
	}
	if !slices.IsSorted(got) {
		t.Errorf("supported features are not ascending by name: %v", got)
	}

	seen := map[features.FeatureName]bool{}
	for _, name := range got {
		if seen[name] {
			t.Errorf("supported feature %q is listed twice", name)
		}
		seen[name] = true

		if features.GetFeature(name).Name != name {
			t.Errorf("supported feature %q is not one the gateway-api module defines", name)
		}
	}
}
