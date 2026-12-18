package attach

import (
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

type (
	gatewayFinding  = finding[gatewayv1.GatewayConditionReason]
	listenerFinding = finding[gatewayv1.ListenerConditionReason]
)

// listenerState is one listener and what was decided about it.
type listenerState struct {
	spec *gatewayv1.Listener
	// protocol is empty when the listener's protocol is not served.
	protocol ir.Protocol
	kinds    []gatewayv1.RouteGroupKind
	// defect is what is wrong with the listener on its own.
	defect *listenerFinding
	// conflict is what it shares with another listener and may not.
	conflict *listenerFinding
	// unresolved are the references that do not resolve.
	unresolved []listenerFinding
	// withheld says the Gateway as a whole is not accepted.
	withheld bool
}

// refuse returns why the Gateway is not accepted whatever its listeners.
func refuse(gateway *gatewayv1.Gateway) *gatewayFinding {
	if infra := gateway.Spec.Infrastructure; infra != nil && infra.ParametersRef != nil {
		return &gatewayFinding{
			reason:  gatewayv1.GatewayReasonInvalidParameters,
			message: "spec.infrastructure.parametersRef is set, but Gateway parameters are not supported",
		}
	}
	return nil
}

func (w *world) listeners(withheld bool) []*listenerState {
	specs := w.gateway.Spec.Listeners
	states := make([]*listenerState, 0, len(specs))
	for idx := range specs {
		state := w.listener(&specs[idx])
		state.withheld = withheld
		states = append(states, state)
	}
	markConflicts(states)
	return states
}

func (w *world) listener(spec *gatewayv1.Listener) *listenerState {
	state := &listenerState{
		spec:     spec,
		protocol: servedProtocol(spec.Protocol),
	}

	var badKinds []listenerFinding
	state.kinds, badKinds = routeKinds(spec.AllowedRoutes)
	if state.protocol == "" {
		state.defect = &listenerFinding{
			reason:  gatewayv1.ListenerReasonUnsupportedProtocol,
			message: fmt.Sprintf("Protocol %s is not supported: only HTTP is", spec.Protocol),
		}
		state.unresolved = badKinds
		return state
	}

	state.unresolved = append(state.unresolved, badKinds...)
	return state
}

func servedProtocol(protocol gatewayv1.ProtocolType) ir.Protocol {
	switch protocol {
	case gatewayv1.HTTPProtocolType:
		return ir.ProtocolHTTP
	case gatewayv1.HTTPSProtocolType, gatewayv1.TLSProtocolType, gatewayv1.TCPProtocolType, gatewayv1.UDPProtocolType:
		return ""
	default:
		return ""
	}
}

// routeKinds returns the route kinds a listener takes, which the api wants
// listed even when the listener names others it cannot take.
func routeKinds(allowed *gatewayv1.AllowedRoutes) ([]gatewayv1.RouteGroupKind, []listenerFinding) {
	if allowed == nil || len(allowed.Kinds) == 0 {
		return []gatewayv1.RouteGroupKind{}, nil
	}

	kinds := []gatewayv1.RouteGroupKind{}
	var unknown []string
	for _, kind := range allowed.Kinds {
		group := deref(kind.Group, gatewayv1.GroupName)
		unknown = append(unknown, describeKind(group, kind.Kind))
	}
	return kinds, []listenerFinding{{
		reason: gatewayv1.ListenerReasonInvalidRouteKinds,
		message: fmt.Sprintf("allowedRoutes.kinds names %s, which this listener cannot take",
			strings.Join(unknown, ", ")),
	}}
}

// markConflicts refuses the listeners of a port that listeners of more than
// one protocol share: a port carries one protocol. Listeners whose protocol
// is not served are refused on their own and take no part.
func markConflicts(states []*listenerState) {
	for _, state := range states {
		if state.protocol == "" {
			continue
		}
		var sharing []string
		mixed := false
		for _, other := range states {
			if other.protocol == "" || other.spec.Port != state.spec.Port {
				continue
			}
			sharing = append(sharing, string(other.spec.Name))
			mixed = mixed || other.protocol != state.protocol
		}
		if mixed {
			state.conflict = &listenerFinding{
				reason:  gatewayv1.ListenerReasonProtocolConflict,
				message: fmt.Sprintf("Port %d is shared by %s, which differ in protocol", state.spec.Port, listed(sharing)),
			}
		}
	}
}

// valid reports whether the listener is accepted.
func (s *listenerState) valid() bool {
	return s.defect == nil && s.conflict == nil
}

// serving reports whether the listener goes into the intermediate form.
// Route kinds it names and cannot take do not stop it serving.
func (s *listenerState) serving() bool {
	if s.withheld || !s.valid() {
		return false
	}
	return s.protocol == ir.ProtocolHTTP
}

func (s *listenerState) status(generation int64) gatewayv1.ListenerStatus {
	conditions := []metav1.Condition{s.accepted(generation), s.resolved(generation), s.conflicted(generation)}

	return gatewayv1.ListenerStatus{
		Name:           s.spec.Name,
		SupportedKinds: s.kinds,
		Conditions:     conditions,
	}
}

func (s *listenerState) accepted(generation int64) metav1.Condition {
	switch {
	case s.defect != nil:
		return newCondition(gatewayv1.ListenerConditionAccepted, false, s.defect.reason, generation, s.defect.message)
	case s.conflict != nil:
		// the port is taken from it, which the api names PortUnavailable
		return newCondition(gatewayv1.ListenerConditionAccepted, false, gatewayv1.ListenerReasonPortUnavailable,
			generation, s.conflict.message)
	}
	return newCondition(gatewayv1.ListenerConditionAccepted, true, gatewayv1.ListenerReasonAccepted,
		generation, "Listener is valid")
}

func (s *listenerState) resolved(generation int64) metav1.Condition {
	if len(s.unresolved) == 0 {
		return newCondition(gatewayv1.ListenerConditionResolvedRefs, true, gatewayv1.ListenerReasonResolvedRefs,
			generation, "All references are resolved")
	}

	messages := make([]string, 0, len(s.unresolved))
	for _, problem := range s.unresolved {
		messages = append(messages, problem.message)
	}
	return newCondition(gatewayv1.ListenerConditionResolvedRefs, false, s.unresolved[0].reason,
		generation, strings.Join(messages, "; "))
}

func (s *listenerState) conflicted(generation int64) metav1.Condition {
	if s.conflict != nil {
		return newCondition(gatewayv1.ListenerConditionConflicted, true, s.conflict.reason, generation, s.conflict.message)
	}
	return newCondition(gatewayv1.ListenerConditionConflicted, false, gatewayv1.ListenerReasonNoConflicts,
		generation, "No conflict with another listener")
}

// gatewayAccepted follows the api: a Gateway stands while one listener does,
// and says so when some do not.
func gatewayAccepted(generation int64, refusal *gatewayFinding, states []*listenerState) metav1.Condition {
	if refusal != nil {
		return newCondition(gatewayv1.GatewayConditionAccepted, false, refusal.reason, generation, refusal.message)
	}

	var valid, invalid []string
	for _, state := range states {
		if state.valid() {
			valid = append(valid, string(state.spec.Name))
			continue
		}
		reason := gatewayv1.ListenerReasonPortUnavailable
		if state.defect != nil {
			reason = state.defect.reason
		}
		invalid = append(invalid, fmt.Sprintf("%s (%s)", state.spec.Name, reason))
	}

	switch {
	case len(states) == 0:
		return newCondition(gatewayv1.GatewayConditionAccepted, false, gatewayv1.GatewayReasonListenersNotValid,
			generation, "Gateway has no listeners")
	case len(valid) == 0:
		return newCondition(gatewayv1.GatewayConditionAccepted, false, gatewayv1.GatewayReasonListenersNotValid,
			generation, "No listener is valid: "+strings.Join(invalid, ", "))
	case len(invalid) > 0:
		return newCondition(gatewayv1.GatewayConditionAccepted, true, gatewayv1.GatewayReasonListenersNotValid,
			generation, fmt.Sprintf("Listeners not valid: %s; valid: %s",
				strings.Join(invalid, ", "), strings.Join(valid, ", ")))
	}
	return newCondition(gatewayv1.GatewayConditionAccepted, true, gatewayv1.GatewayReasonAccepted,
		generation, "All listeners are valid")
}
