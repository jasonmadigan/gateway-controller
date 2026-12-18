package attach

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// bumped is a Gateway after its listeners were patched.
func bumped(original *gatewayv1.Gateway, listeners ...gatewayv1.Listener) *gatewayv1.Gateway {
	changed := original.DeepCopy()
	changed.Generation++
	changed.Spec.Listeners = listeners
	return changed
}

// withoutRouteKinds is a listener that takes no route kind it names.
func withoutRouteKinds(name string, conditions ...want) listenerWant {
	return listenerWant{name: name, kinds: []gatewayv1.RouteGroupKind{}, conditions: conditions}
}

func TestGatewayConformance(t *testing.T) {
	removeListener := gateway("gateway-remove-listener",
		listener("https", gatewayv1.HTTPSProtocolType, 443, gatewayv1.Hostname("secure.test.com"),
			gatewayv1.NamespacesFromAll, certificateRef(infraCertificate, infraNS)),
		listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromAll))
	generationBump := gateway("gateway-observed-generation-bump",
		listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.Hostname("bar.com"), gatewayv1.NamespacesFromAll))
	longName := "gateway-name-maximum-length-" + strings.Repeat("a", 253-len("gateway-name-maximum-length-"))
	selectInfra := &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: infraNS}}

	run(t, []scenario{
		{
			name: "GatewayListenerUnsupportedProtocol/no listener accepted",
			cluster: conformanceBase().add(gateway("gateway-only-unsupported-protocols",
				listener("invalid", "INVALID", 1111))),
			gateway:  "gateway-only-unsupported-protocols",
			accepted: fails(gatewayv1.GatewayConditionAccepted, gatewayv1.GatewayReasonListenersNotValid),
			listeners: []listenerWant{withoutRouteKinds("invalid",
				refusedListener(gatewayv1.ListenerReasonUnsupportedProtocol), listenerResolved, notConflicted)},
			served: nothingServed,
		},
		{
			name: "GatewayListenerUnsupportedProtocol/one listener accepted",
			cluster: conformanceBase().add(gateway("gateway-supported-and-unsupported-protocols",
				listener("http", gatewayv1.HTTPProtocolType, 80),
				listener("invalid", "INVALID", 1111))),
			gateway:  "gateway-supported-and-unsupported-protocols",
			accepted: holds(gatewayv1.GatewayConditionAccepted, gatewayv1.GatewayReasonListenersNotValid),
			listeners: []listenerWant{
				healthy("http", 0),
				withoutRouteKinds("invalid",
					refusedListener(gatewayv1.ListenerReasonUnsupportedProtocol), listenerResolved, notConflicted),
			},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name: "GatewayInvalidRouteKind/only an invalid kind",
			cluster: conformanceBase().add(gateway("gateway-only-invalid-route-kind",
				listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromAll, routeKind("InvalidRoute")))),
			gateway:  "gateway-only-invalid-route-kind",
			accepted: gatewayAcceptedWant,
			listeners: []listenerWant{withoutRouteKinds("http",
				listenerAccepted, unresolvedListener(gatewayv1.ListenerReasonInvalidRouteKinds), notConflicted)},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name: "GatewayInvalidRouteKind/an invalid kind beside HTTPRoute",
			cluster: conformanceBase().add(gateway("gateway-supported-and-invalid-route-kind",
				listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromAll,
					routeKind("InvalidRoute"), routeKind("HTTPRoute")))),
			gateway:  "gateway-supported-and-invalid-route-kind",
			accepted: gatewayAcceptedWant,
			listeners: []listenerWant{{
				name: "http", kinds: httpRouteKinds,
				conditions: []want{
					listenerAccepted, unresolvedListener(gatewayv1.ListenerReasonInvalidRouteKinds), notConflicted,
				},
			}},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name: "GatewayModifyListeners/after a listener is removed",
			cluster: conformanceBase().add(modifiedListenersRoute("http-route-2", removeListener),
				bumped(removeListener, removeListener.Spec.Listeners[1])),
			gateway:   "gateway-remove-listener",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "http-route-2")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(infraNS, "http-route-2", 0), anyHost, everything, forwardTo(group(1, infraV1...)))))}}
			},
		},
		{
			name: "GatewayNameMaximumLength",
			cluster: conformanceBase().add(gateway(longName,
				listener("http", gatewayv1.HTTPProtocolType, 80))),
			gateway:   longName,
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 0)},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", ""))}}
			},
		},
		{
			name: "GatewayObservedGenerationBump/after a listener is added",
			cluster: conformanceBase().add(bumped(generationBump, generationBump.Spec.Listeners[0],
				listener("alternate", gatewayv1.HTTPProtocolType, 80, gatewayv1.Hostname("foo.com"),
					gatewayv1.NamespacesFromAll))),
			gateway:   "gateway-observed-generation-bump",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 0), healthy("alternate", 0)},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("http", "bar.com"), servedListener("alternate", "foo.com"))}}
			},
		},
		{
			// what this package reports is only ever its own condition
			// types; merging them beside others' is the reconciler's
			name: "GatewayPreserveForeignConditions/after the generation bump",
			cluster: conformanceBase().add(bumped(gateway("gateway-preserve-foreign-conditions"),
				listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame,
					gatewayv1.Hostname("second.example.com")))),
			gateway:   "gateway-preserve-foreign-conditions",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 0)},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("http", "second.example.com"))}}
			},
		},
		{
			name: "GatewayWithAttachedRoutes/one route",
			cluster: conformanceBase().add(
				gateway("gateway-with-one-attached-route",
					listener("http", gatewayv1.HTTPProtocolType, 80, routeKind("HTTPRoute"), selectInfra)),
				route(infraNS, "http-route-1", parent("gateway-with-one-attached-route", gatewayv1.Namespace(infraNS)),
					rule(backend("infra-backend-v1", 8080)))),
			gateway:   "gateway-with-one-attached-route",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "http-route-1")},
			served: func(c *cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", servedRule(
					c.source(infraNS, "http-route-1", 0), anyHost, everything, forwardTo(group(1, infraV1...)))))}}
			},
		},
		{
			name: "GatewayWithAttachedRoutes/two routes and one not accepted",
			cluster: conformanceBase().add(
				gateway("gateway-with-two-attached-routes", listener("http", gatewayv1.HTTPProtocolType, 80,
					gatewayv1.Hostname("foo.example.com"), routeKind("HTTPRoute"), selectInfra)),
				route(infraNS, "http-route-2", parent("gateway-with-two-attached-routes", gatewayv1.Namespace(infraNS)),
					rule(backend("infra-backend-v1", 8080))),
				route(infraNS, "http-route-3", parent("gateway-with-two-attached-routes", gatewayv1.Namespace(infraNS)),
					rule(backend("infra-backend-v1", 8080))),
				route(infraNS, "http-route-not-accepted", gatewayv1.Hostname("not-accepted.test.com"),
					parent("gateway-with-two-attached-routes", gatewayv1.Namespace(infraNS)),
					rule(backend("infra-backend-v1", 8080)))),
			gateway:   "gateway-with-two-attached-routes",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 2)},
			routes: []routeWant{
				accepted(infraNS, "http-route-2"),
				accepted(infraNS, "http-route-3"),
				{namespace: infraNS, name: "http-route-not-accepted", parents: [][]want{{
					rejectedRoute(gatewayv1.RouteReasonNoMatchingListenerHostname), routeResolved,
				}}},
			},
			served: func(c *cluster) *ir.Gateway {
				fooExample := []string{"foo.example.com"}
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "foo.example.com",
					servedRule(c.source(infraNS, "http-route-2", 0), fooExample, everything, forwardTo(group(1, infraV1...))),
					servedRule(c.source(infraNS, "http-route-3", 0), fooExample, everything, forwardTo(group(1, infraV1...))),
				))}}
			},
		},
	})
}

// modifiedListenersRoute is a route of gateway-modify-listeners.yaml.
func modifiedListenersRoute(name string, parentGateway *gatewayv1.Gateway) *gatewayv1.HTTPRoute {
	return route(infraNS, name, parent(parentGateway.Name, gatewayv1.Namespace(infraNS)),
		rule(backend("infra-backend-v1", 8080)))
}
