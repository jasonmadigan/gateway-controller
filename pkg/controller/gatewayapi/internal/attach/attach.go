package attach

import (
	"cmp"
	"errors"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

const (
	groupCore gatewayv1.Group = ""
)

// world is an Input, indexed.
type world struct {
	gateway *gatewayv1.Gateway
}

// Attach decides what the Gateway serves and what it reports.
func Attach(in *Input) (*Output, error) {
	indexed, err := index(in)
	if err != nil {
		return nil, err
	}

	refusal := refuse(in.Gateway)
	listeners := indexed.listeners(refusal != nil)

	generation := in.Gateway.Generation
	out := &Output{
		Gateway:    serve(listeners),
		Conditions: []metav1.Condition{gatewayAccepted(generation, refusal, listeners)},
		Listeners:  make([]gatewayv1.ListenerStatus, 0, len(listeners)),
	}
	for _, listener := range listeners {
		out.Listeners = append(out.Listeners, listener.status(generation))
	}
	return out, nil
}

func index(in *Input) (*world, error) {
	if in == nil || in.Gateway == nil {
		return nil, errors.New("attach: no gateway given")
	}

	indexed := &world{
		gateway: in.Gateway,
	}
	return indexed, nil
}

// serve builds the intermediate form: the listeners that serve.
func serve(listeners []*listenerState) *ir.Gateway {
	gateway := &ir.Gateway{}
	for _, listener := range listeners {
		if !listener.serving() {
			continue
		}
		at := slices.IndexFunc(gateway.Ports, func(port ir.Port) bool { return port.Number == listener.spec.Port })
		if at < 0 {
			at = len(gateway.Ports)
			gateway.Ports = append(gateway.Ports, ir.Port{Number: listener.spec.Port, Protocol: listener.protocol})
		}

		served := ir.Listener{
			Name: string(listener.spec.Name),
		}
		gateway.Ports[at].Listeners = append(gateway.Ports[at].Listeners, served)
	}

	slices.SortFunc(gateway.Ports, func(left, right ir.Port) int { return cmp.Compare(left.Number, right.Number) })
	return gateway
}
