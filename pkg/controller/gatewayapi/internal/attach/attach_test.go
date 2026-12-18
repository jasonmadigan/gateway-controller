package attach

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

func TestFirstScenario(t *testing.T) {
	run(t, []scenario{
		{
			name:      "base manifests: same-namespace",
			cluster:   conformanceBase(),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
		{
			name:      "base manifests: all-namespaces",
			cluster:   conformanceBase(),
			gateway:   "all-namespaces",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
		{
			name:      "base manifests: backend-namespaces",
			cluster:   conformanceBase(),
			gateway:   "backend-namespaces",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http")},
			served: func(*cluster) *ir.Gateway {
				return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http"))}}
			},
		},
	})
}

func TestAttachRefusesInput(t *testing.T) {
	c := conformanceBase()
	valid := func() *Input { return c.input("same-namespace") }

	cases := []struct {
		name  string
		input func() *Input
	}{
		{name: "nothing", input: func() *Input { return nil }},
		{name: "no Gateway", input: func() *Input { in := valid(); in.Gateway = nil; return in }},
	}
	for _, current := range cases {
		t.Run(current.name, func(t *testing.T) {
			if out, err := Attach(current.input()); err == nil {
				t.Errorf("Attach() = %v, want an error", out)
			}
		})
	}
}

// the conditions this package writes leave lastTransitionTime to the
// reconciler, which meta.SetStatusCondition stamps
func TestConditionsCarryNoTransitionTime(t *testing.T) {
	out := mustAttach(t, conformanceBase().input("same-namespace"))
	conditions := append([]metav1.Condition{}, out.Conditions...)
	for _, listenerStatus := range out.Listeners {
		conditions = append(conditions, listenerStatus.Conditions...)
	}
	for _, condition := range conditions {
		if !condition.LastTransitionTime.IsZero() {
			t.Errorf("%s has lastTransitionTime %s", condition.Type, condition.LastTransitionTime)
		}
	}
}
