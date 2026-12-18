package attach

import (
	"testing"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// decisionGateway is a Gateway of the infra namespace for the listener
// decisions.
func decisionGateway(listeners ...gatewayv1.Listener) *gatewayv1.Gateway {
	return gateway("decision", listeners...)
}

func TestListenerDecisions(t *testing.T) {
	withParameters := decisionGateway(listener("http", gatewayv1.HTTPProtocolType, 80))
	withParameters.Spec.Infrastructure = &gatewayv1.GatewayInfrastructure{
		ParametersRef: &gatewayv1.LocalParametersReference{Kind: "ConfigMap", Name: "parameters"},
	}

	run(t, []scenario{
		{
			name:      "Gateway parameters are refused rather than ignored",
			cluster:   conformanceBase().add(withParameters),
			gateway:   "decision",
			accepted:  fails(gatewayv1.GatewayConditionAccepted, gatewayv1.GatewayReasonInvalidParameters),
			listeners: []listenerWant{healthy("http")},
			served:    nothingServed,
		},
	})
}
