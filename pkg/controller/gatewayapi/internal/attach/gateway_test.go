package attach

import (
	"strings"
	"testing"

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
				healthy("http"),
				withoutRouteKinds("invalid",
					refusedListener(gatewayv1.ListenerReasonUnsupportedProtocol), listenerResolved, notConflicted),
			},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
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
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
		{
			name: "GatewayModifyListeners/after a listener is removed",
			cluster: conformanceBase().add(
				bumped(removeListener, removeListener.Spec.Listeners[1])),
			gateway:   "gateway-remove-listener",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
		{
			name: "GatewayNameMaximumLength",
			cluster: conformanceBase().add(gateway(longName,
				listener("http", gatewayv1.HTTPProtocolType, 80))),
			gateway:   longName,
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
		{
			name: "GatewayObservedGenerationBump/after a listener is added",
			cluster: conformanceBase().add(bumped(generationBump, generationBump.Spec.Listeners[0],
				listener("alternate", gatewayv1.HTTPProtocolType, 80, gatewayv1.Hostname("foo.com"),
					gatewayv1.NamespacesFromAll))),
			gateway:   "gateway-observed-generation-bump",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http"), healthy("alternate")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("http"), servedListener("alternate"))}}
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
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP,
					servedListener("http"))}}
			},
		},
	})
}
