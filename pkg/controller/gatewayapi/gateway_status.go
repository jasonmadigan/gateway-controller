package gatewayapi

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/attach"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/compile"
)

const (
	// what the api allows a condition message and a gateway's addresses
	maxMessageLength = 32768
	maxAddresses     = 16
)

// the condition types this controller answers for. it sets them, removes the
// ones it no longer reports, and leaves every other type as it found it.
var (
	gatewayConditionTypes = sets.New(
		string(gatewayv1.GatewayConditionAccepted),
		string(gatewayv1.GatewayConditionProgrammed),
		string(gatewayv1.GatewayConditionResolvedRefs),
	)
	listenerConditionTypes = sets.New(
		string(gatewayv1.ListenerConditionAccepted),
		string(gatewayv1.ListenerConditionProgrammed),
		string(gatewayv1.ListenerConditionResolvedRefs),
		string(gatewayv1.ListenerConditionConflicted),
	)
)

// mergeConditions returns existing with the conditions this controller
// answers for brought in line with desired, each at the generation given. a
// condition whose status has not changed keeps its transition time.
func mergeConditions(existing, desired []metav1.Condition, generation int64, owned func(string) bool) []metav1.Condition {
	wanted := sets.New[string]()
	for i := range desired {
		wanted.Insert(desired[i].Type)
	}

	merged := make([]metav1.Condition, 0, len(existing)+len(desired))
	for i := range existing {
		if !owned(existing[i].Type) || wanted.Has(existing[i].Type) {
			merged = append(merged, existing[i])
		}
	}
	for i := range desired {
		condition := desired[i]
		condition.ObservedGeneration = generation
		condition.Message = truncate(condition.Message)
		meta.SetStatusCondition(&merged, condition)
	}
	return merged
}

func truncate(message string) string {
	if len(message) <= maxMessageLength {
		return message
	}
	end := maxMessageLength
	for end > 0 && !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end]
}

// setGatewayStatus writes into the gateway's status what attach decided, the
// gateway's Programmed condition, the addresses it was given and why the
// listeners that are not served are not.
func setGatewayStatus(gateway *gatewayv1.Gateway, attached *attach.Output, programmed metav1.Condition,
	addresses []gatewayv1.GatewayStatusAddress, unserved map[gatewayv1.SectionName]string,
) {
	gateway.Status.Conditions = mergeConditions(gateway.Status.Conditions,
		append(slices.Clone(attached.Conditions), programmed), gateway.Generation, gatewayConditionTypes.Has)
	gateway.Status.Addresses = addresses

	listeners := make([]gatewayv1.ListenerStatus, 0, len(attached.Listeners))
	for i := range attached.Listeners {
		desired := &attached.Listeners[i]
		var existing []metav1.Condition
		if at := slices.IndexFunc(gateway.Status.Listeners, func(status gatewayv1.ListenerStatus) bool {
			return status.Name == desired.Name
		}); at >= 0 {
			existing = gateway.Status.Listeners[at].Conditions
		}
		conditions := append(slices.Clone(desired.Conditions), listenerProgrammed(programmed, unserved[desired.Name]))
		listeners = append(listeners, gatewayv1.ListenerStatus{
			Name:           desired.Name,
			SupportedKinds: desired.SupportedKinds,
			Conditions:     mergeConditions(existing, conditions, gateway.Generation, listenerConditionTypes.Has),
		})
	}
	gateway.Status.Listeners = listeners
}

// setRefusedStatus reports a gateway the controller does not serve: neither
// accepted nor programmed, without an address, and with no listener served.
// each listener keeps its entry, and with it the conditions others put there.
func setRefusedStatus(gateway *gatewayv1.Gateway, message string) {
	refused := func(conditionType, reason string) metav1.Condition {
		return metav1.Condition{Type: conditionType, Status: metav1.ConditionFalse, Reason: reason, Message: message}
	}
	gateway.Status.Conditions = mergeConditions(gateway.Status.Conditions, []metav1.Condition{
		refused(string(gatewayv1.GatewayConditionAccepted), string(gatewayv1.GatewayReasonInvalid)),
		refused(string(gatewayv1.GatewayConditionProgrammed), string(gatewayv1.GatewayReasonInvalid)),
	}, gateway.Generation, gatewayConditionTypes.Has)
	gateway.Status.Addresses = nil

	listeners := make([]gatewayv1.ListenerStatus, 0, len(gateway.Spec.Listeners))
	for i := range gateway.Spec.Listeners {
		// the api requires the kinds, which only attach works out
		status := gatewayv1.ListenerStatus{Name: gateway.Spec.Listeners[i].Name, SupportedKinds: []gatewayv1.RouteGroupKind{}}
		if at := slices.IndexFunc(gateway.Status.Listeners, func(existing gatewayv1.ListenerStatus) bool {
			return existing.Name == status.Name
		}); at >= 0 {
			if kinds := gateway.Status.Listeners[at].SupportedKinds; kinds != nil {
				status.SupportedKinds = kinds
			}
			status.Conditions = gateway.Status.Listeners[at].Conditions
		}
		status.Conditions = mergeConditions(status.Conditions, []metav1.Condition{
			refused(string(gatewayv1.ListenerConditionProgrammed), string(gatewayv1.ListenerReasonInvalid)),
		}, gateway.Generation, listenerConditionTypes.Has)
		listeners = append(listeners, status)
	}
	gateway.Status.Listeners = listeners
}

// unservedListeners says why each listener that is not served is not: attach
// left it out or compile made nothing of its port. compiled is nil when
// compile did not run, and then only attach has a say.
func unservedListeners(attached *attach.Output, compiled *compile.Output) map[gatewayv1.SectionName]string {
	ports := map[gatewayv1.SectionName]int32{}
	if attached.Gateway != nil {
		for _, port := range attached.Gateway.Ports {
			for _, listener := range port.Listeners {
				ports[gatewayv1.SectionName(listener.Name)] = port.Number
			}
		}
	}
	compiledPorts := sets.New[int32]()
	if compiled != nil {
		for _, extras := range compiled.Listeners {
			compiledPorts.Insert(extras.ServicePort)
		}
	}

	unserved := map[gatewayv1.SectionName]string{}
	for i := range attached.Listeners {
		name := attached.Listeners[i].Name
		port, kept := ports[name]
		switch {
		case !kept:
			unserved[name] = leftOutByAttach(attached, &attached.Listeners[i])
		case compiled != nil && !compiledPorts.Has(port):
			unserved[name] = fmt.Sprintf("Nothing on port %d compiles to Praxis configuration, so the listener is not served", port)
		}
	}
	return unserved
}

// leftOutByAttach says why attach left a listener out, from what it reports.
func leftOutByAttach(attached *attach.Output, listener *gatewayv1.ListenerStatus) string {
	switch {
	case !meta.IsStatusConditionTrue(listener.Conditions, string(gatewayv1.ListenerConditionAccepted)):
		return "The listener is not valid, so it is not served"
	case !meta.IsStatusConditionTrue(attached.Conditions, string(gatewayv1.GatewayConditionAccepted)):
		return "The Gateway is not accepted, so the listener is not served"
	}
	return "The listener is not served"
}

// listenerProgrammed follows the gateway's condition on a listener that is
// served, and says why one is not when it is not. the api gives a listener
// fewer reasons than a gateway.
func listenerProgrammed(gateway metav1.Condition, unserved string) metav1.Condition {
	condition := metav1.Condition{
		Type:    string(gatewayv1.ListenerConditionProgrammed),
		Status:  metav1.ConditionFalse,
		Reason:  string(gatewayv1.ListenerReasonInvalid),
		Message: unserved,
	}
	if unserved != "" {
		return condition
	}

	condition.Status, condition.Message = gateway.Status, gateway.Message
	switch gateway.Reason {
	case string(gatewayv1.GatewayReasonProgrammed):
		condition.Reason = string(gatewayv1.ListenerReasonProgrammed)
	case string(gatewayv1.GatewayReasonInvalid):
		condition.Reason = string(gatewayv1.ListenerReasonInvalid)
	default:
		condition.Reason = string(gatewayv1.ListenerReasonPending)
	}
	return condition
}

// serviceAddresses returns what the service's load balancer was given.
func serviceAddresses(service *corev1.Service) []gatewayv1.GatewayStatusAddress {
	var addresses []gatewayv1.GatewayStatusAddress
	for _, ingress := range service.Status.LoadBalancer.Ingress {
		switch {
		case ingress.IP != "":
			addresses = append(addresses, gatewayv1.GatewayStatusAddress{
				Type: new(gatewayv1.IPAddressType), Value: ingress.IP,
			})
		case ingress.Hostname != "":
			addresses = append(addresses, gatewayv1.GatewayStatusAddress{
				Type: new(gatewayv1.HostnameAddressType), Value: ingress.Hostname,
			})
		}
	}
	return addresses[:min(len(addresses), maxAddresses)]
}

// unmetAddresses lists what the gateway's spec.addresses asks for that it was
// not given. the controller cannot ask the load balancer for an address, so
// all it can do with a request is report it when it goes unmet.
func unmetAddresses(requested []gatewayv1.GatewaySpecAddress, given []gatewayv1.GatewayStatusAddress) []string {
	addressType := func(field *gatewayv1.AddressType) gatewayv1.AddressType {
		if field == nil || *field == "" {
			return gatewayv1.IPAddressType
		}
		return *field
	}
	same := func(wanted, got string) bool {
		wantedIP, wantedErr := netip.ParseAddr(wanted)
		gotIP, gotErr := netip.ParseAddr(got)
		if wantedErr == nil && gotErr == nil {
			return wantedIP == gotIP
		}
		return wanted == got
	}

	var unmet []string
	for _, wanted := range requested {
		kind := addressType(wanted.Type)
		if slices.ContainsFunc(given, func(got gatewayv1.GatewayStatusAddress) bool {
			return addressType(got.Type) == kind && (wanted.Value == "" || same(wanted.Value, got.Value))
		}) {
			continue
		}
		if wanted.Value == "" {
			unmet = append(unmet, "any "+string(kind))
		} else {
			unmet = append(unmet, string(kind)+" "+wanted.Value)
		}
	}
	return unmet
}

// patchGatewayStatus writes the gateway's status when it differs from the
// original read. a merge patch replaces each list whole, so it is locked on
// the version read: a stale read conflicts and is retried rather than dropping
// what another writer added.
func (r *GatewayReconciler) patchGatewayStatus(ctx context.Context, original, gateway *gatewayv1.Gateway) error {
	if equality.Semantic.DeepEqual(original.Status, gateway.Status) {
		return nil
	}

	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, gateway, patch); err != nil {
		return fmt.Errorf("patch gateway status: %w", err)
	}
	return nil
}
