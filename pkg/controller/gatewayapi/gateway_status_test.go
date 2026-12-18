package gatewayapi

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/attach"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/compile"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

func TestMergeConditions(t *testing.T) {
	t.Parallel()

	accepted := string(gatewayv1.GatewayConditionAccepted)
	programmed := string(gatewayv1.GatewayConditionProgrammed)
	resolved := string(gatewayv1.GatewayConditionResolvedRefs)
	stamped := func(c metav1.Condition) metav1.Condition {
		c.ObservedGeneration, c.LastTransitionTime = 1, metav1.Unix(0, 0)
		return c
	}
	existing := []metav1.Condition{
		stamped(condition(accepted, metav1.ConditionTrue, "Accepted")),
		theirs(),
		stamped(condition(programmed, metav1.ConditionFalse, "Pending")),
		stamped(condition(resolved, metav1.ConditionTrue, "ResolvedRefs")),
	}
	desired := []metav1.Condition{
		condition(accepted, metav1.ConditionTrue, "Accepted"),
		condition(programmed, metav1.ConditionTrue, "Programmed"),
	}

	merged := mergeConditions(existing, desired, 2, gatewayConditionTypes.Has)

	if got := meta.FindStatusCondition(merged, theirs().Type); got == nil || *got != theirs() {
		t.Errorf("another writer's condition = %v, want it untouched", got)
	}
	if meta.FindStatusCondition(merged, resolved) != nil {
		t.Error("kept a condition of this controller's that it no longer reports")
	}
	for _, conditionType := range []string{accepted, programmed} {
		got := meta.FindStatusCondition(merged, conditionType)
		if got == nil || got.ObservedGeneration != 2 {
			t.Fatalf("%s = %+v, want it at generation 2", conditionType, got)
		}
	}
	if got := meta.FindStatusCondition(merged, accepted); !got.LastTransitionTime.Equal(&existing[0].LastTransitionTime) {
		t.Errorf("Accepted moved at %s without changing status", got.LastTransitionTime)
	}
	if got := meta.FindStatusCondition(merged, programmed); got.LastTransitionTime.Equal(&existing[2].LastTransitionTime) {
		t.Error("Programmed changed status and kept its transition time")
	}
	if existing[0].ObservedGeneration != 1 {
		t.Error("mergeConditions changed what it was given")
	}
}

func TestTruncate(t *testing.T) {
	t.Parallel()

	if got := truncate("short"); got != "short" {
		t.Errorf("truncate() = %q", got)
	}
	// a multi-byte rune straddles the limit
	long := strings.Repeat("a", maxMessageLength-1) + "é" + "tail"
	got := truncate(long)
	if len(got) > maxMessageLength || !utf8.ValidString(got) || got != strings.Repeat("a", maxMessageLength-1) {
		t.Errorf("truncate() kept %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

func TestListenerProgrammed(t *testing.T) {
	t.Parallel()

	gateway := func(status metav1.ConditionStatus, reason gatewayv1.GatewayConditionReason) metav1.Condition {
		return condition(string(gatewayv1.GatewayConditionProgrammed), status, string(reason))
	}
	tests := []struct {
		name     string
		gateway  metav1.Condition
		unserved string
		status   metav1.ConditionStatus
		reason   gatewayv1.ListenerConditionReason
	}{
		{"programmed", gateway(metav1.ConditionTrue, gatewayv1.GatewayReasonProgrammed), "",
			metav1.ConditionTrue, gatewayv1.ListenerReasonProgrammed},
		{"invalid", gateway(metav1.ConditionFalse, gatewayv1.GatewayReasonInvalid), "",
			metav1.ConditionFalse, gatewayv1.ListenerReasonInvalid},
		{"pending", gateway(metav1.ConditionFalse, gatewayv1.GatewayReasonPending), "",
			metav1.ConditionFalse, gatewayv1.ListenerReasonPending},
		{"no address, which a listener has no reason for", gateway(metav1.ConditionFalse, gatewayv1.GatewayReasonAddressNotAssigned), "",
			metav1.ConditionFalse, gatewayv1.ListenerReasonPending},
		{"no resources, which a listener has no reason for either", gateway(metav1.ConditionFalse, gatewayv1.GatewayReasonNoResources), "",
			metav1.ConditionFalse, gatewayv1.ListenerReasonPending},
		{"not served, whatever the gateway", gateway(metav1.ConditionTrue, gatewayv1.GatewayReasonProgrammed), "not served",
			metav1.ConditionFalse, gatewayv1.ListenerReasonInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := listenerProgrammed(tt.gateway, tt.unserved)
			if got.Type != string(gatewayv1.ListenerConditionProgrammed) || got.Status != tt.status ||
				got.Reason != string(tt.reason) || got.Message == "" {
				t.Errorf("listenerProgrammed() = %+v, want %s/%s with a message", got, tt.status, tt.reason)
			}
		})
	}
}

func TestServiceAddresses(t *testing.T) {
	t.Parallel()

	service := &corev1.Service{}
	service.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{
		{IP: "192.0.2.10"}, {Hostname: "lb.example.com"}, {}, {IP: "2001:db8::1", Hostname: "ignored.example.com"},
	}
	want := []gatewayv1.GatewayStatusAddress{
		{Type: new(gatewayv1.IPAddressType), Value: "192.0.2.10"},
		{Type: new(gatewayv1.HostnameAddressType), Value: "lb.example.com"},
		{Type: new(gatewayv1.IPAddressType), Value: "2001:db8::1"},
	}
	if got := serviceAddresses(service); !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("serviceAddresses() = %+v, want %+v", got, want)
	}

	service.Status.LoadBalancer.Ingress = nil
	for i := range maxAddresses + 1 {
		service.Status.LoadBalancer.Ingress = append(service.Status.LoadBalancer.Ingress,
			corev1.LoadBalancerIngress{IP: fmt.Sprintf("192.0.2.%d", i)})
	}
	if got := serviceAddresses(service); len(got) != maxAddresses {
		t.Errorf("serviceAddresses() gave %d addresses, the api takes %d", len(got), maxAddresses)
	}
}

func TestSetGatewayStatus(t *testing.T) {
	t.Parallel()

	listener := func(name string, conditions ...metav1.Condition) gatewayv1.ListenerStatus {
		return gatewayv1.ListenerStatus{Name: gatewayv1.SectionName(name), Conditions: conditions}
	}
	accepted := condition(string(gatewayv1.ListenerConditionAccepted), metav1.ConditionTrue, "Accepted")
	gateway := testGateway(func(gateway *gatewayv1.Gateway) {
		gateway.Generation = 3
		gateway.Status.Listeners = []gatewayv1.ListenerStatus{
			listener("gone", accepted),
			listener("https", theirs()),
		}
	})
	attached := &attach.Output{
		Gateway: &ir.Gateway{Ports: []ir.Port{{Number: 80, Listeners: []ir.Listener{{Name: "http"}}}}},
		Conditions: []metav1.Condition{condition(string(gatewayv1.GatewayConditionAccepted), metav1.ConditionTrue,
			string(gatewayv1.GatewayReasonListenersNotValid))},
		Listeners: []gatewayv1.ListenerStatus{
			{Name: "http", Conditions: []metav1.Condition{accepted}},
			{Name: "https", Conditions: []metav1.Condition{condition(string(gatewayv1.ListenerConditionResolvedRefs),
				metav1.ConditionFalse, string(gatewayv1.ListenerReasonInvalidCertificateRef))}},
		},
	}
	programmed := condition(string(gatewayv1.GatewayConditionProgrammed), metav1.ConditionTrue,
		string(gatewayv1.GatewayReasonProgrammed))
	addresses := []gatewayv1.GatewayStatusAddress{{Type: new(gatewayv1.IPAddressType), Value: "192.0.2.10"}}

	setGatewayStatus(gateway, attached, programmed, addresses, unservedListeners(attached, nil))

	requireCondition(t, gateway.Status.Conditions, string(gatewayv1.GatewayConditionAccepted), metav1.ConditionTrue,
		string(gatewayv1.GatewayReasonListenersNotValid), 3)
	requireCondition(t, gateway.Status.Conditions, string(gatewayv1.GatewayConditionProgrammed), metav1.ConditionTrue,
		string(gatewayv1.GatewayReasonProgrammed), 3)
	if !equality.Semantic.DeepEqual(gateway.Status.Addresses, addresses) {
		t.Errorf("addresses = %+v, want %+v", gateway.Status.Addresses, addresses)
	}

	// one status per listener attach reports, in its order; the one gone from
	// the spec goes from the status
	listeners := gateway.Status.Listeners
	if len(listeners) != 2 || listeners[0].Name != "http" || listeners[1].Name != "https" {
		t.Fatalf("listeners = %+v, want http and https", listeners)
	}
	requireCondition(t, listeners[0].Conditions, string(gatewayv1.ListenerConditionProgrammed), metav1.ConditionTrue,
		string(gatewayv1.ListenerReasonProgrammed), 3)
	// valid listeners follow the gateway; the invalid one is not served
	requireCondition(t, listeners[1].Conditions, string(gatewayv1.ListenerConditionProgrammed), metav1.ConditionFalse,
		string(gatewayv1.ListenerReasonInvalid), 3)
	if got := meta.FindStatusCondition(listeners[1].Conditions, theirs().Type); got == nil || *got != theirs() {
		t.Errorf("another writer's listener condition = %v, want it kept", got)
	}
}

func TestUnservedListeners(t *testing.T) {
	t.Parallel()

	listener := func(name string, conditions ...metav1.Condition) gatewayv1.ListenerStatus {
		return gatewayv1.ListenerStatus{Name: gatewayv1.SectionName(name), Conditions: conditions}
	}
	valid := condition(string(gatewayv1.ListenerConditionAccepted), metav1.ConditionTrue,
		string(gatewayv1.ListenerReasonAccepted))
	invalid := condition(string(gatewayv1.ListenerConditionAccepted), metav1.ConditionFalse,
		string(gatewayv1.ListenerReasonUnsupportedProtocol))
	attached := &attach.Output{
		Gateway: &ir.Gateway{Ports: []ir.Port{
			{Number: 80, Listeners: []ir.Listener{{Name: "http"}}},
			{Number: 443, Listeners: []ir.Listener{{Name: "https-b"}}},
		}},
		Conditions: []metav1.Condition{condition(string(gatewayv1.GatewayConditionAccepted), metav1.ConditionTrue,
			string(gatewayv1.GatewayReasonListenersNotValid))},
		Listeners: []gatewayv1.ListenerStatus{
			listener("http", valid), listener("https-b", valid), listener("bad", invalid),
			// valid, and left out for a reason attach does not report
			listener("unexplained", valid),
		},
	}
	// compile served port 80 alone
	compiled := &compile.Output{
		Listeners: map[string]compile.ListenerExtras{"port-80": {ServicePort: 80}},
	}

	want := map[gatewayv1.SectionName]string{
		"https-b":     "Nothing on port 443 compiles to Praxis configuration, so the listener is not served",
		"bad":         "The listener is not valid, so it is not served",
		"unexplained": "The listener is not served",
	}
	if got := unservedListeners(attached, compiled); !maps.Equal(got, want) {
		t.Errorf("unservedListeners() = %v, want %v", got, want)
	}
	// without compile's word, only attach's counts
	if got, want := unservedListeners(attached, nil), map[gatewayv1.SectionName]string{
		"bad": want["bad"], "unexplained": want["unexplained"],
	}; !maps.Equal(got, want) {
		t.Errorf("unservedListeners() before compile = %v, want %v", got, want)
	}

	// a gateway that is not accepted serves none of its listeners, valid or not
	refused := &attach.Output{
		Gateway: &ir.Gateway{},
		Conditions: []metav1.Condition{condition(string(gatewayv1.GatewayConditionAccepted), metav1.ConditionFalse,
			string(gatewayv1.GatewayReasonInvalidParameters))},
		Listeners: []gatewayv1.ListenerStatus{listener("http", valid), listener("bad", invalid)},
	}
	want = map[gatewayv1.SectionName]string{
		"http": "The Gateway is not accepted, so the listener is not served",
		"bad":  "The listener is not valid, so it is not served",
	}
	if got := unservedListeners(refused, &compile.Output{}); !maps.Equal(got, want) {
		t.Errorf("unservedListeners() of a gateway not accepted = %v, want %v", got, want)
	}
}

func TestUnmetAddresses(t *testing.T) {
	t.Parallel()

	ip := func(value string) gatewayv1.GatewayStatusAddress {
		return gatewayv1.GatewayStatusAddress{Type: new(gatewayv1.IPAddressType), Value: value}
	}
	hostname := gatewayv1.GatewayStatusAddress{Type: new(gatewayv1.HostnameAddressType), Value: "lb.example.com"}
	asked := func(kind *gatewayv1.AddressType, value string) gatewayv1.GatewaySpecAddress {
		return gatewayv1.GatewaySpecAddress{Type: kind, Value: value}
	}

	tests := []struct {
		name      string
		requested []gatewayv1.GatewaySpecAddress
		given     []gatewayv1.GatewayStatusAddress
		want      []string
	}{
		{name: "nothing asked for", given: []gatewayv1.GatewayStatusAddress{ip("192.0.2.10")}},
		{
			name:      "the address given",
			requested: []gatewayv1.GatewaySpecAddress{asked(new(gatewayv1.IPAddressType), "192.0.2.10")},
			given:     []gatewayv1.GatewayStatusAddress{ip("192.0.2.10")},
		},
		{
			name:      "the address given, spelt another way",
			requested: []gatewayv1.GatewaySpecAddress{asked(nil, "2001:db8:0:0::1")},
			given:     []gatewayv1.GatewayStatusAddress{ip("2001:db8::1")},
		},
		{
			name:      "any address of a type given",
			requested: []gatewayv1.GatewaySpecAddress{asked(nil, "")},
			given:     []gatewayv1.GatewayStatusAddress{ip("192.0.2.10")},
		},
		{
			name: "addresses not given",
			requested: []gatewayv1.GatewaySpecAddress{
				asked(new(gatewayv1.IPAddressType), "192.0.2.99"), asked(new(gatewayv1.HostnameAddressType), ""),
				asked(new(gatewayv1.NamedAddressType), "reserved"),
			},
			given: []gatewayv1.GatewayStatusAddress{ip("192.0.2.10")},
			want:  []string{"IPAddress 192.0.2.99", "any Hostname", "NamedAddress reserved"},
		},
		{
			name:      "a hostname given for an address asked for",
			requested: []gatewayv1.GatewaySpecAddress{asked(nil, "")},
			given:     []gatewayv1.GatewayStatusAddress{hostname},
			want:      []string{"any IPAddress"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := unmetAddresses(tt.requested, tt.given); !slices.Equal(got, tt.want) {
				t.Errorf("unmetAddresses() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetRefusedStatus(t *testing.T) {
	t.Parallel()

	kinds := []gatewayv1.RouteGroupKind{{Kind: "HTTPRoute"}}
	resolved := condition(string(gatewayv1.ListenerConditionResolvedRefs), metav1.ConditionTrue, "ResolvedRefs")
	gateway := testGateway(func(gateway *gatewayv1.Gateway) {
		gateway.Generation = 2
		gateway.Spec.Listeners = append(gateway.Spec.Listeners, gatewayv1.Listener{Name: "added", Port: 8081})
		gateway.Status.Conditions = append(gateway.Status.Conditions, theirs(),
			condition(string(gatewayv1.GatewayConditionResolvedRefs), metav1.ConditionTrue, "ResolvedRefs"))
		gateway.Status.Addresses = []gatewayv1.GatewayStatusAddress{{Value: "192.0.2.10"}}
		gateway.Status.Listeners = []gatewayv1.ListenerStatus{{
			Name: "http", SupportedKinds: kinds, AttachedRoutes: 3, Conditions: []metav1.Condition{resolved, theirs()},
		}}
	})

	setRefusedStatus(gateway, "GatewayClass \"praxis\" is not accepted: because")

	for _, conditionType := range []gatewayv1.GatewayConditionType{
		gatewayv1.GatewayConditionAccepted, gatewayv1.GatewayConditionProgrammed,
	} {
		got := requireCondition(t, gateway.Status.Conditions, string(conditionType), metav1.ConditionFalse,
			string(gatewayv1.GatewayReasonInvalid), 2)
		if got.Message != "GatewayClass \"praxis\" is not accepted: because" {
			t.Errorf("%s message = %q", conditionType, got.Message)
		}
	}
	if meta.FindStatusCondition(gateway.Status.Conditions, string(gatewayv1.GatewayConditionResolvedRefs)) != nil {
		t.Error("kept a condition of this controller's that it no longer reports")
	}
	if meta.FindStatusCondition(gateway.Status.Conditions, theirs().Type) == nil {
		t.Error("dropped another writer's condition")
	}
	if len(gateway.Status.Addresses) != 0 {
		t.Errorf("addresses = %v with nothing published", gateway.Status.Addresses)
	}

	listeners := gateway.Status.Listeners
	if len(listeners) != 2 || listeners[0].Name != "http" || listeners[1].Name != "added" {
		t.Fatalf("listeners = %+v, want one for each in the spec", listeners)
	}
	for _, listener := range listeners {
		requireCondition(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed), metav1.ConditionFalse,
			string(gatewayv1.ListenerReasonInvalid), 2)
		if listener.AttachedRoutes != 0 || listener.SupportedKinds == nil {
			t.Errorf("listener %s = %+v, want no routes and the kinds it had", listener.Name, listener)
		}
		if meta.FindStatusCondition(listener.Conditions, resolved.Type) != nil {
			t.Errorf("listener %s kept a condition this controller no longer reports", listener.Name)
		}
	}
	if !equality.Semantic.DeepEqual(listeners[0].SupportedKinds, kinds) {
		t.Errorf("supportedKinds = %v, want %v", listeners[0].SupportedKinds, kinds)
	}
	if meta.FindStatusCondition(listeners[0].Conditions, theirs().Type) == nil {
		t.Error("dropped another writer's listener condition")
	}
}
