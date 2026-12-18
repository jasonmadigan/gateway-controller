package compile

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
)

// a model of how praxis v0.8.0 (git c3d2ae3) reads the filters this package
// emits, after its source under crates/: the static_response
// filter under filter/src/builtins/http. it reads only the emitted spec, so it
// shares nothing with the code under test

// modelFilter is one filter of a listener's pipeline, with its own config decoded
type modelFilter struct {
	name, kind string

	status int
}

type modelHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// strictDecode fails on keys the model does not know, as praxis fails on
// keys it does not know
func strictDecode(raw []byte, into any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// decodePipeline returns the listener's pipeline: the filters of its chains in order
func decodePipeline(spec *praxisv1alpha1.ProxySpec, listener *praxisv1alpha1.Listener) ([]modelFilter, error) {
	var filters []modelFilter
	for _, name := range listener.FilterChains {
		at := slices.IndexFunc(spec.FilterChains, func(chain praxisv1alpha1.ProxyFilterChain) bool { return chain.Name == name })
		if at < 0 {
			return nil, fmt.Errorf("listener %q references unknown chain %q", listener.Name, name)
		}
		if len(spec.FilterChains[at].Conditions) > 0 {
			return nil, fmt.Errorf("chain %q has conditions, which the model does not know", name)
		}
		for _, entry := range spec.FilterChains[at].Filters {
			filter, err := decodeFilter(&entry)
			if err != nil {
				return nil, fmt.Errorf("chain %q: filter %q: %w", name, entry.Name, err)
			}
			filters = append(filters, filter)
		}
	}
	return filters, nil
}

func decodeFilter(entry *praxisv1alpha1.FilterEntry) (modelFilter, error) {
	if entry.InlineFilter == nil || entry.InlineFilter.Config == nil || entry.Ref != nil ||
		len(entry.Conditions)+len(entry.ResponseConditions) > 0 || entry.FailureMode != nil {
		return modelFilter{}, fmt.Errorf("not a plain inline filter")
	}
	filter := modelFilter{name: entry.Name, kind: entry.InlineFilter.Type}
	var err error
	raw := entry.InlineFilter.Config.Raw
	switch filter.kind {
	case "static_response":
		var config struct {
			Status  int           `json:"status"`
			Headers []modelHeader `json:"headers"`
			Body    *string       `json:"body"`
		}
		err = strictDecode(raw, &config)
		filter.status = config.Status
	default:
		err = fmt.Errorf("type %q, which the model does not know", filter.kind)
	}
	return filter, err
}
