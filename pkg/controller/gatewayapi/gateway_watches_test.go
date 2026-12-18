package gatewayapi

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// watchedCluster is what the watch mappings are tested against: two gateways
// of the test class in infra.
func watchedCluster(t *testing.T) *GatewayReconciler {
	t.Helper()

	edge := testGateway()
	plain := testGateway(func(gateway *gatewayv1.Gateway) { gateway.Name, gateway.UID = "plain", "plain-uid" })
	theirsGateway := testGateway(func(gateway *gatewayv1.Gateway) {
		gateway.Name, gateway.Namespace, gateway.Spec.GatewayClassName = "theirs", "apps", "other"
	})

	c := workloadClient(t, interceptor.Funcs{}, edge, plain, theirsGateway)
	return gatewayReconciler(t, c, &translation{})
}

func requests(names ...string) []reconcile.Request {
	out := make([]reconcile.Request, 0, len(names))
	for _, name := range names {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: name}})
	}
	return out
}

func requireRequests(t *testing.T, what string, got, want []reconcile.Request) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("%s maps to %v, want %v", what, got, want)
	}
}

func TestGatewaysOfClass(t *testing.T) {
	t.Parallel()

	r := watchedCluster(t)

	requireRequests(t, "the class", r.gatewaysOfClass(t.Context(), asRaw(t, testClass(ControllerName))), requests("edge", "plain"))
}

func TestClassChanges(t *testing.T) {
	t.Parallel()

	passes := classChanges()
	class, other := testClass(ControllerName), testClass(otherController)
	withParameters := func(class *gatewayv1.GatewayClass) *gatewayv1.GatewayClass {
		class = class.DeepCopy()
		class.Spec.ParametersRef = parametersRef()
		return class
	}
	described := class.DeepCopy()
	described.Spec.Description = new("described")
	ours, theirs := asRaw(t, class), asRaw(t, other)
	refused, theirsRefused := asRaw(t, withParameters(class)), asRaw(t, withParameters(other))

	if !passes.Create(event.CreateEvent{Object: ours}) || !passes.Delete(event.DeleteEvent{Object: ours}) {
		t.Error("a class of this controller coming or going does not pass")
	}
	if passes.Create(event.CreateEvent{Object: theirs}) || passes.Delete(event.DeleteEvent{Object: theirs}) {
		t.Error("another controller's class passes")
	}
	if !passes.Update(event.UpdateEvent{ObjectOld: ours, ObjectNew: refused}) ||
		!passes.Update(event.UpdateEvent{ObjectOld: refused, ObjectNew: ours}) {
		t.Error("a class that stops or starts being accepted does not pass")
	}
	if passes.Update(event.UpdateEvent{ObjectOld: ours, ObjectNew: asRaw(t, described)}) {
		t.Error("a change that leaves the class accepted passes")
	}
	if passes.Update(event.UpdateEvent{ObjectOld: theirs, ObjectNew: theirsRefused}) {
		t.Error("a change to another controller's class passes")
	}
}
