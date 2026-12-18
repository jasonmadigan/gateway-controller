package attach

import (
	"cmp"
	"fmt"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// filterSet is what a rule's filters come to.
type filterSet struct {
	// guarded says a filter that decides whether requests may pass cannot
	// run.
	guarded bool
	// problem is why the filters cannot be served as written.
	problem *routeFinding
}

func translateFilters(field string, specs []gatewayv1.HTTPRouteFilter, refs *references) filterSet {
	var set filterSet
	for idx := range specs {
		spec := &specs[idx]
		if blocked := guard(spec); blocked != nil {
			set.guarded = true
			refs.fail(blocked.reason, "%s.filters[%d]: %s", field, idx, blocked.message)
			continue
		}
		problem := translateFilter(spec)
		if problem != nil {
			problem.message = fmt.Sprintf("filters[%d]: %s", idx, problem.message)
			set.problem = cmp.Or(set.problem, problem)
		}
	}
	return set
}

// guard returns why a filter that decides whether a request may pass cannot
// run. The api wants such requests failed rather than let through: an
// ExtensionRef that does not resolve must answer with an error, and
// ExternalAuth must fail closed.
func guard(spec *gatewayv1.HTTPRouteFilter) *routeFinding {
	switch spec.Type {
	case gatewayv1.HTTPRouteFilterExtensionRef:
		message := "ExtensionRef names nothing"
		if ref := spec.ExtensionRef; ref != nil {
			message = fmt.Sprintf("%s %s is not a filter this Gateway can run",
				describeKind(ref.Group, ref.Kind), ref.Name)
		}
		return &routeFinding{reason: gatewayv1.RouteReasonInvalidKind, message: message}
	case gatewayv1.HTTPRouteFilterExternalAuth:
		return &routeFinding{reason: gatewayv1.RouteReasonInvalidKind, message: "ExternalAuth filters are not supported"}
	case gatewayv1.HTTPRouteFilterRequestHeaderModifier, gatewayv1.HTTPRouteFilterResponseHeaderModifier,
		gatewayv1.HTTPRouteFilterRequestRedirect, gatewayv1.HTTPRouteFilterURLRewrite,
		gatewayv1.HTTPRouteFilterRequestMirror, gatewayv1.HTTPRouteFilterCORS:
		return nil
	default:
		return nil
	}
}

func translateFilter(spec *gatewayv1.HTTPRouteFilter) *routeFinding {
	switch spec.Type {
	case gatewayv1.HTTPRouteFilterRequestHeaderModifier, gatewayv1.HTTPRouteFilterResponseHeaderModifier,
		gatewayv1.HTTPRouteFilterRequestRedirect, gatewayv1.HTTPRouteFilterURLRewrite,
		gatewayv1.HTTPRouteFilterRequestMirror, gatewayv1.HTTPRouteFilterCORS,
		gatewayv1.HTTPRouteFilterExternalAuth, gatewayv1.HTTPRouteFilterExtensionRef:
		return unsupported("%s filters are not supported", spec.Type)
	default:
		return unsupported("filter type %s is not supported", spec.Type)
	}
}
