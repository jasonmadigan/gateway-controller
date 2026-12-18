package attach

import (
	"testing"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// hostnameIntersection transcribes tests/httproute-hostname-intersection.yaml.
func hostnameIntersection() *cluster {
	intersection := parent("httproute-hostname-intersection", gatewayv1.Namespace(infraNS))
	return conformanceBase().add(
		gateway("httproute-hostname-intersection",
			listener("listener-1", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("very.specific.com")),
			listener("listener-2", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("*.wildcard.io")),
			listener("listener-3", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("*.anotherwildcard.io"))),
		gateway("httproute-hostname-intersection-all",
			listener("listener-1", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame)),
		route(infraNS, "specific-host-matches-listener-specific-host", intersection,
			gatewayv1.Hostname("non.matching.com"), gatewayv1.Hostname("*.nonmatchingwildcard.io"),
			gatewayv1.Hostname("very.specific.com"),
			rule(match(prefix("/s1")), backend("infra-backend-v1", 8080))),
		route(infraNS, "specific-host-matches-listener-wildcard-host", intersection,
			gatewayv1.Hostname("non.matching.com"), gatewayv1.Hostname("wildcard.io"),
			gatewayv1.Hostname("foo.wildcard.io"), gatewayv1.Hostname("bar.wildcard.io"),
			gatewayv1.Hostname("foo.bar.wildcard.io"),
			rule(match(prefix("/s2")), backend("infra-backend-v2", 8080))),
		route(infraNS, "wildcard-host-matches-listener-specific-host", intersection,
			gatewayv1.Hostname("non.matching.com"), gatewayv1.Hostname("*.specific.com"),
			rule(match(prefix("/s3")), backend("infra-backend-v3", 8080))),
		route(infraNS, "wildcard-host-matches-listener-wildcard-host", intersection,
			gatewayv1.Hostname("*.anotherwildcard.io"),
			rule(match(prefix("/s4")), backend("infra-backend-v1", 8080))),
		route(infraNS, "no-intersecting-hosts", intersection,
			gatewayv1.Hostname("specific.but.wrong.com"), gatewayv1.Hostname("wildcard.io"),
			rule(match(prefix("/s5")), backend("infra-backend-v2", 8080))),
		route(infraNS, "httproute-hostname-intersection-all",
			parent("httproute-hostname-intersection-all", gatewayv1.Namespace(infraNS)),
			gatewayv1.Hostname("first.com"), gatewayv1.Hostname("sub.first.com"),
			gatewayv1.Hostname("second.com"), gatewayv1.Hostname("sub.second.com"),
			rule(backend("infra-backend-v2", 8080))),
	)
}

// listenerHostnameMatching transcribes
// tests/httproute-listener-hostname-matching.yaml.
func listenerHostnameMatching() *cluster {
	matching := func(section string) gatewayv1.ParentReference {
		return parent("httproute-listener-hostname-matching", gatewayv1.Namespace(infraNS), gatewayv1.SectionName(section))
	}
	return conformanceBase().add(
		gateway("httproute-listener-hostname-matching",
			listener("listener-1", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("bar.com")),
			listener("listener-2", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("foo.bar.com")),
			listener("listener-3", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("*.bar.com")),
			listener("listener-4", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
				gatewayv1.Hostname("*.foo.com"))),
		route(infraNS, "backend-v1", matching("listener-1"), rule(backend("infra-backend-v1", 8080))),
		route(infraNS, "backend-v2", matching("listener-2"), rule(backend("infra-backend-v2", 8080))),
		route(infraNS, "backend-v3", matching("listener-3"), matching("listener-4"),
			rule(backend("infra-backend-v3", 8080))),
	)
}

// multipleGateways transcribes tests/httproute-multiple-gateways.yaml.
func multipleGateways() *cluster {
	return conformanceBase().add(
		route(infraNS, "multiple-gateways-shared-route", parent("same-namespace"), parent("all-namespaces"),
			rule(match(prefix("/shared")), backend("infra-backend-v1", 8080))),
		route(infraNS, "same-namespace-dedicated-route", parent("same-namespace"),
			rule(match(prefix("/")), backend("infra-backend-v2", 8080))),
		route(infraNS, "all-namespaces-dedicated-route", parent("all-namespaces"),
			rule(match(prefix("/")), backend("infra-backend-v3", 8080))),
	)
}

func TestRouteAttachmentConformance(t *testing.T) {
	generationBump := route(infraNS, "observed-generation-bump", parent("same-namespace"),
		rule(backend("infra-backend-v1", 8080)))
	bumpedRoute := generationBump.DeepCopy()
	bumpedRoute.Generation++
	bumpedRoute.Spec.Rules[0].BackendRefs[0].Name = "infra-backend-v2"

	run(t, []scenario{
		{
			name: "HTTPRouteCrossNamespace",
			cluster: conformanceBase().add(route(webNS, "cross-namespace",
				parent("backend-namespaces", gatewayv1.Namespace(infraNS)), rule(backend("web-backend", 8080)))),
			gateway:   "backend-namespaces",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(webNS, "cross-namespace")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(webNS, "cross-namespace", 0), anyHost, everything, forwardTo(group(1, web...)))))}}
			},
		},
		{
			name:     "HTTPRouteHostnameIntersection/listeners with hostnames",
			cluster:  hostnameIntersection(),
			gateway:  "httproute-hostname-intersection",
			accepted: gatewayAcceptedWant,
			listeners: []listenerWant{
				healthy("listener-1", 2), healthy("listener-2", 1), healthy("listener-3", 1),
			},
			routes: []routeWant{
				accepted(infraNS, "specific-host-matches-listener-specific-host"),
				accepted(infraNS, "specific-host-matches-listener-wildcard-host"),
				accepted(infraNS, "wildcard-host-matches-listener-specific-host"),
				accepted(infraNS, "wildcard-host-matches-listener-wildcard-host"),
				{namespace: infraNS, name: "no-intersecting-hosts", parents: [][]want{{
					rejectedRoute(gatewayv1.RouteReasonNoMatchingListenerHostname), routeResolved,
				}}},
			},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("listener-1", "very.specific.com",
						servedRule(c.source(infraNS, "specific-host-matches-listener-specific-host", 0),
							[]string{"very.specific.com"}, []ir.Match{matchPrefix("/s1")}, forwardTo(group(1, infraV1...))),
						servedRule(c.source(infraNS, "wildcard-host-matches-listener-specific-host", 0),
							[]string{"very.specific.com"}, []ir.Match{matchPrefix("/s3")}, forwardTo(group(1, infraV3...)))),
					servedListener("listener-2", "*.wildcard.io",
						servedRule(c.source(infraNS, "specific-host-matches-listener-wildcard-host", 0),
							[]string{"foo.wildcard.io", "bar.wildcard.io", "foo.bar.wildcard.io"},
							[]ir.Match{matchPrefix("/s2")}, forwardTo(group(1, infraV2...)))),
					servedListener("listener-3", "*.anotherwildcard.io",
						servedRule(c.source(infraNS, "wildcard-host-matches-listener-wildcard-host", 0),
							[]string{"*.anotherwildcard.io"}, []ir.Match{matchPrefix("/s4")}, forwardTo(group(1, infraV1...)))),
				)}}
			},
		},
		{
			name:      "HTTPRouteHostnameIntersection/a listener without a hostname",
			cluster:   hostnameIntersection(),
			gateway:   "httproute-hostname-intersection-all",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("listener-1", 1)},
			routes:    []routeWant{accepted(infraNS, "httproute-hostname-intersection-all")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("listener-1", "",
					servedRule(c.source(infraNS, "httproute-hostname-intersection-all", 0),
						[]string{"first.com", "sub.first.com", "second.com", "sub.second.com"}, everything,
						forwardTo(group(1, infraV2...)))))}}
			},
		},
		{
			name: "HTTPRouteInvalidCrossNamespaceParentRef",
			cluster: conformanceBase().add(route(webNS, "invalid-cross-namespace-parent-ref",
				parent("same-namespace", gatewayv1.Namespace(infraNS)), rule(backend("web-backend", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 0)},
			routes: []routeWant{{namespace: webNS, name: "invalid-cross-namespace-parent-ref", parents: [][]want{{
				rejectedRoute(gatewayv1.RouteReasonNotAllowedByListeners), routeResolved,
			}}}},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name: "HTTPRouteInvalidParentRefNotMatchingSectionName",
			cluster: conformanceBase().add(route(infraNS, "httproute-listener-not-matching-section-name",
				parent("same-namespace", gatewayv1.Namespace(infraNS), int32(80), gatewayv1.SectionName("http1")),
				rule(backend("infra-backend-v1", 8080, gatewayv1.Kind("Service"))))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 0)},
			routes: []routeWant{{namespace: infraNS, name: "httproute-listener-not-matching-section-name",
				parents: [][]want{{rejectedRoute(gatewayv1.RouteReasonNoMatchingParent), routeResolved}}}},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name:     "HTTPRouteListenerHostnameMatching",
			cluster:  listenerHostnameMatching(),
			gateway:  "httproute-listener-hostname-matching",
			accepted: gatewayAcceptedWant,
			listeners: []listenerWant{
				healthy("listener-1", 1), healthy("listener-2", 1), healthy("listener-3", 1), healthy("listener-4", 1),
			},
			routes: []routeWant{
				accepted(infraNS, "backend-v1"),
				accepted(infraNS, "backend-v2"),
				{namespace: infraNS, name: "backend-v3", parents: [][]want{
					{routeAccepted, routeResolved}, {routeAccepted, routeResolved},
				}},
			},
			served: func(c *cluster) *ir.Gateway {
				v3 := c.source(infraNS, "backend-v3", 0)
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("listener-1", "bar.com", servedRule(c.source(infraNS, "backend-v1", 0),
						[]string{"bar.com"}, everything, forwardTo(group(1, infraV1...)))),
					servedListener("listener-2", "foo.bar.com", servedRule(c.source(infraNS, "backend-v2", 0),
						[]string{"foo.bar.com"}, everything, forwardTo(group(1, infraV2...)))),
					servedListener("listener-3", "*.bar.com",
						servedRule(v3, []string{"*.bar.com"}, everything, forwardTo(group(1, infraV3...)))),
					servedListener("listener-4", "*.foo.com",
						servedRule(v3, []string{"*.foo.com"}, everything, forwardTo(group(1, infraV3...)))),
				)}}
			},
		},
		{
			name:      "HTTPRouteMultipleGateways/same-namespace",
			cluster:   multipleGateways(),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 2)},
			routes: []routeWant{
				accepted(infraNS, "multiple-gateways-shared-route"),
				accepted(infraNS, "same-namespace-dedicated-route"),
			},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "",
					servedRule(c.source(infraNS, "multiple-gateways-shared-route", 0), anyHost,
						[]ir.Match{matchPrefix("/shared")}, forwardTo(group(1, infraV1...))),
					servedRule(c.source(infraNS, "same-namespace-dedicated-route", 0), anyHost, everything,
						forwardTo(group(1, infraV2...))),
				))}}
			},
		},
		{
			name:      "HTTPRouteMultipleGateways/all-namespaces",
			cluster:   multipleGateways(),
			gateway:   "all-namespaces",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 2)},
			routes: []routeWant{
				accepted(infraNS, "multiple-gateways-shared-route"),
				accepted(infraNS, "all-namespaces-dedicated-route"),
			},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "",
					servedRule(c.source(infraNS, "multiple-gateways-shared-route", 0), anyHost,
						[]ir.Match{matchPrefix("/shared")}, forwardTo(group(1, infraV1...))),
					servedRule(c.source(infraNS, "all-namespaces-dedicated-route", 0), anyHost, everything,
						forwardTo(group(1, infraV3...))),
				))}}
			},
		},
		{
			name:      "HTTPRouteObservedGenerationBump/before the change",
			cluster:   conformanceBase().add(generationBump),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "observed-generation-bump")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(infraNS, "observed-generation-bump", 0), anyHost, everything, forwardTo(group(1, infraV1...)))))}}
			},
		},
		{
			name:      "HTTPRouteObservedGenerationBump/after the change",
			cluster:   conformanceBase().add(bumpedRoute),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "observed-generation-bump")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(infraNS, "observed-generation-bump", 0), anyHost, everything, forwardTo(group(1, infraV2...)))))}}
			},
		},
		{
			// the entry for the Gateway nobody manages is not this
			// package's to report; merging it is the reconciler's
			name: "HTTPRoutePreserveForeignStatus",
			cluster: conformanceBase().add(route(infraNS, "preserve-foreign-status",
				parent("same-namespace"), parent("unmanaged-gateway"),
				rule(match(prefix("/preserve-foreign-status")), backend("infra-backend-v1", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "preserve-foreign-status")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(infraNS, "preserve-foreign-status", 0), anyHost,
					[]ir.Match{matchPrefix("/preserve-foreign-status")}, forwardTo(group(1, infraV1...)))))}}
			},
		},
	})
}
