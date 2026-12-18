package attach

import (
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/diff"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// want is a condition by type, status and reason, which is all the suite
// compares.
type want struct {
	kind   string
	status metav1.ConditionStatus
	reason string
}

func holds[Kind, Reason ~string](kind Kind, reason Reason) want {
	return want{kind: string(kind), status: metav1.ConditionTrue, reason: string(reason)}
}

func fails[Kind, Reason ~string](kind Kind, reason Reason) want {
	return want{kind: string(kind), status: metav1.ConditionFalse, reason: string(reason)}
}

var (
	gatewayAcceptedWant = holds(gatewayv1.GatewayConditionAccepted, gatewayv1.GatewayReasonAccepted)

	listenerAccepted = holds(gatewayv1.ListenerConditionAccepted, gatewayv1.ListenerReasonAccepted)
	listenerResolved = holds(gatewayv1.ListenerConditionResolvedRefs, gatewayv1.ListenerReasonResolvedRefs)
	notConflicted    = fails(gatewayv1.ListenerConditionConflicted, gatewayv1.ListenerReasonNoConflicts)
)

func unresolvedListener(reason gatewayv1.ListenerConditionReason) want {
	return fails(gatewayv1.ListenerConditionResolvedRefs, reason)
}

func refusedListener(reason gatewayv1.ListenerConditionReason) want {
	return fails(gatewayv1.ListenerConditionAccepted, reason)
}

// listenerWant is a listener status: every condition it carries is listed.
type listenerWant struct {
	name       string
	kinds      []gatewayv1.RouteGroupKind
	conditions []want
}

// healthy is a listener that has nothing wrong with it.
func healthy(name string) listenerWant {
	return listenerWant{
		name:       name,
		kinds:      []gatewayv1.RouteGroupKind{},
		conditions: []want{listenerAccepted, listenerResolved, notConflicted},
	}
}

// scenario is one Gateway of a cluster and everything Attach must say
// about it.
type scenario struct {
	name      string
	cluster   *cluster
	gateway   string
	accepted  want
	listeners []listenerWant
	served    func(c *cluster) *ir.Gateway
}

func run(t *testing.T, scenarios []scenario) {
	t.Helper()

	for _, current := range scenarios {
		t.Run(current.name, func(t *testing.T) {
			in := current.cluster.input(current.gateway)
			out := mustAttach(t, in)
			requireConditions(t, "Gateway", out.Conditions, in.Gateway.Generation, []want{current.accepted})
			requireListeners(t, in, out, current.listeners)
			requireServed(t, out, current.served(current.cluster))
		})
	}
}

// mustAttach attaches, and fails unless the input is left as it was.
func mustAttach(t *testing.T, in *Input) *Output {
	t.Helper()

	before := snapshot(in)
	out, err := Attach(in)
	if err != nil {
		t.Fatalf("Attach() error = %v", err)
	}
	if !reflect.DeepEqual(before, snapshot(in)) {
		t.Fatal("Attach() changed its input")
	}

	return out
}

// snapshot deep copies every object an Input points to.
func snapshot(in *Input) []any {
	copies := make([]any, 0, 1)
	copies = append(copies, in.Gateway.DeepCopy())
	return copies
}

// requireConditions checks that the conditions are exactly those wanted,
// each current and explained.
func requireConditions(t *testing.T, what string, got []metav1.Condition, generation int64, wants []want) {
	t.Helper()

	if len(got) != len(wants) {
		t.Errorf("%s has conditions %s, want %s", what, describe(got), wantsString(wants))
		return
	}
	for _, wanted := range wants {
		at := slices.IndexFunc(got, func(condition metav1.Condition) bool { return condition.Type == wanted.kind })
		if at < 0 {
			t.Errorf("%s has no %s condition", what, wanted.kind)
			continue
		}
		condition := got[at]
		if condition.Status != wanted.status || condition.Reason != wanted.reason {
			t.Errorf("%s %s = %s/%s (%q), want %s/%s",
				what, wanted.kind, condition.Status, condition.Reason, condition.Message, wanted.status, wanted.reason)
		}
		if condition.ObservedGeneration != generation {
			t.Errorf("%s %s observedGeneration = %d, want %d", what, wanted.kind, condition.ObservedGeneration, generation)
		}
		if condition.Message == "" {
			t.Errorf("%s %s has no message", what, wanted.kind)
		}
	}
}

func describe(conditions []metav1.Condition) string {
	described := make([]want, 0, len(conditions))
	for _, condition := range conditions {
		described = append(described, want{kind: condition.Type, status: condition.Status, reason: condition.Reason})
	}
	return wantsString(described)
}

func wantsString(wants []want) string {
	var text string
	for _, wanted := range wants {
		text += "[" + wanted.kind + " " + string(wanted.status) + " " + wanted.reason + "]"
	}
	return text
}

func requireListeners(t *testing.T, in *Input, out *Output, wants []listenerWant) {
	t.Helper()

	if len(out.Listeners) != len(wants) {
		t.Fatalf("%d listener statuses, want %d", len(out.Listeners), len(wants))
	}
	for idx, wanted := range wants {
		got := out.Listeners[idx]
		if string(got.Name) != wanted.name {
			t.Errorf("listener status %d is %s, want %s", idx, got.Name, wanted.name)
			continue
		}
		if len(got.SupportedKinds) != len(wanted.kinds) ||
			(len(wanted.kinds) > 0 && !reflect.DeepEqual(got.SupportedKinds, wanted.kinds)) {
			t.Errorf("listener %s supportedKinds:\n%s", wanted.name, diff.Diff(wanted.kinds, got.SupportedKinds))
		}
		if got.SupportedKinds == nil {
			t.Errorf("listener %s supportedKinds is nil, which the schema refuses", wanted.name)
		}
		requireConditions(t, "listener "+wanted.name, got.Conditions, in.Gateway.Generation, wanted.conditions)
	}
}

func requireServed(t *testing.T, out *Output, want *ir.Gateway) {
	t.Helper()

	if !reflect.DeepEqual(out.Gateway, want) {
		t.Errorf("served:\n%s", diff.Diff(want, out.Gateway))
	}
}

// nothingServed is the intermediate form of a Gateway that serves nothing.
func nothingServed(*cluster) *ir.Gateway {
	return &ir.Gateway{}
}

//nolint:unparam // expectations name each port in full, though every one here is http on 80
func port(number int32, protocol ir.Protocol, listeners ...ir.Listener) ir.Port {
	return ir.Port{Number: number, Protocol: protocol, Listeners: listeners}
}

func servedListener(name string) ir.Listener {
	return ir.Listener{Name: name}
}
