package gatewayapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/attach"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/compile"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// published returns what the test gateway published, nil where it did not.
func published(t *testing.T, c client.Client) []client.Object {
	t.Helper()

	var found []client.Object
	for key, obj := range map[types.NamespacedName]client.Object{
		testConfigKey(t): &corev1.ConfigMap{},
		testWorkloadKey:  &appsv1.Deployment{},
	} {
		if err := c.Get(t.Context(), key, obj); err == nil {
			found = append(found, obj)
		} else if !apierrors.IsNotFound(err) {
			t.Fatalf("get %T %s: %v", obj, key, err)
		}
	}
	service := &corev1.Service{}
	if err := c.Get(t.Context(), testWorkloadKey, service); err == nil {
		found = append(found, service)
	} else if !apierrors.IsNotFound(err) {
		t.Fatalf("get service: %v", err)
	}
	return found
}

func TestReconcilePublishesAWorkloadTheGatewayOwns(t *testing.T) {
	t.Parallel()

	var writes sent
	c := workloadClient(t, writes.funcs(), testGateway())
	tr := &translation{}

	mustReconcileGateway(t, c, tr)

	if got := published(t, c); len(got) != 3 {
		t.Fatalf("published %d objects, want a configmap, a deployment and a service", len(got))
	}
	for _, obj := range published(t, c) {
		owner := metav1.GetControllerOf(obj)
		if owner == nil || owner.Kind != kindGateway || owner.Name != testGatewayKey.Name || owner.UID != "edge-uid" {
			t.Errorf("%T controller = %+v, want the gateway", obj, owner)
		}
		if obj.GetLabels()[managedByLabel] != managedByValue {
			t.Errorf("%T labels = %v, want the managed-by label the manager's caches select on", obj, obj.GetLabels())
		}
	}
	deploy := stored(t, c, &appsv1.Deployment{}, testWorkloadKey)
	if !maps.Equal(deploy.Spec.Selector.MatchLabels, workloadLabels(testWorkload)) {
		t.Errorf("deployment selector = %v, want %v", deploy.Spec.Selector.MatchLabels, workloadLabels(testWorkload))
	}
	if image := deploy.Spec.Template.Spec.Containers[0].Image; image != testImage {
		t.Errorf("image = %q, want %q", image, testImage)
	}
	// a stopping pod goes on accepting until its endpoints are gone
	if lifecycle := deploy.Spec.Template.Spec.Containers[0].Lifecycle; lifecycle == nil || lifecycle.PreStop == nil ||
		lifecycle.PreStop.Sleep == nil {
		t.Errorf("lifecycle = %+v, want a preStop sleep", lifecycle)
	}
	service := stored(t, c, &corev1.Service{}, testWorkloadKey)
	if service.Spec.Type != corev1.ServiceTypeLoadBalancer {
		t.Errorf("service type = %s, want LoadBalancer", service.Spec.Type)
	}

	// what attach decided is reported as it said, and the rollout is awaited
	gateway := storedGateway(t, c)
	requireCondition(t, gateway.Status.Conditions, string(gatewayv1.GatewayConditionAccepted),
		metav1.ConditionTrue, string(gatewayv1.GatewayReasonAccepted), 1)
	requireProgrammed(t, gateway, metav1.ConditionFalse, gatewayv1.GatewayReasonPending, gatewayv1.ListenerReasonPending)
	if len(gateway.Status.Addresses) != 0 {
		t.Errorf("addresses = %v before the load balancer gave one", gateway.Status.Addresses)
	}

	markReady(t, c)
	mustReconcileGateway(t, c, tr)
	requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonAddressNotAssigned,
		gatewayv1.ListenerReasonPending)

	assignAddress(t, c)
	mustReconcileGateway(t, c, tr)
	gateway = storedGateway(t, c)
	requireProgrammed(t, gateway, metav1.ConditionTrue, gatewayv1.GatewayReasonProgrammed, gatewayv1.ListenerReasonProgrammed)
	want := []gatewayv1.GatewayStatusAddress{{Type: new(gatewayv1.IPAddressType), Value: "192.0.2.10"}}
	if !equality.Semantic.DeepEqual(gateway.Status.Addresses, want) {
		t.Errorf("addresses = %+v, want %+v", gateway.Status.Addresses, want)
	}

	// nothing has changed, so a further pass has nothing to send
	writes = sent{}
	mustReconcileGateway(t, c, tr)
	if writes.total() != 0 {
		t.Errorf("an unchanged pass sent %+v", writes)
	}
}

// the controller cannot ask the load balancer for an address, so a request
// for one it was not given is reported rather than ignored
func TestReconcileReportsAnAddressAskedForAndNotGiven(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		requested string
		status    metav1.ConditionStatus
		reason    gatewayv1.GatewayConditionReason
		listener  gatewayv1.ListenerConditionReason
	}{
		{"192.0.2.10", metav1.ConditionTrue, gatewayv1.GatewayReasonProgrammed, gatewayv1.ListenerReasonProgrammed},
		{"192.0.2.99", metav1.ConditionFalse, gatewayv1.GatewayReasonAddressNotUsable, gatewayv1.ListenerReasonPending},
	} {
		t.Run(tt.requested, func(t *testing.T) {
			t.Parallel()

			gateway := testGateway(func(gateway *gatewayv1.Gateway) {
				gateway.Spec.Addresses = []gatewayv1.GatewaySpecAddress{{Value: tt.requested}}
			})
			c := workloadClient(t, interceptor.Funcs{}, gateway)
			mustReconcileGateway(t, c, &translation{})
			markReady(t, c)
			assignAddress(t, c)
			mustReconcileGateway(t, c, &translation{})

			programmed := requireProgrammed(t, storedGateway(t, c), tt.status, tt.reason, tt.listener)
			if tt.status == metav1.ConditionFalse && !strings.Contains(programmed.Message, "IPAddress "+tt.requested) {
				t.Errorf("message = %q, want the address asked for", programmed.Message)
			}
		})
	}
}

func TestReconcileNeverTouchesAGatewayOfAnotherClass(t *testing.T) {
	t.Parallel()

	class := testClass(otherController)
	class.Name = "other"
	gateway := testGateway(func(gateway *gatewayv1.Gateway) { gateway.Spec.GatewayClassName = "other" })
	var writes sent
	c := workloadClient(t, writes.funcs(), class, gateway, testRoute(testRouteName, parentRef("edge")))
	before := storedGateway(t, c)
	tr := &translation{}

	mustReconcileGateway(t, c, tr)

	if writes.total() != 0 {
		t.Errorf("sent %+v for a gateway of another class", writes)
	}
	if tr.input != nil {
		t.Error("attached a gateway of another class")
	}
	if after := storedGateway(t, c); after.ResourceVersion != before.ResourceVersion {
		t.Errorf("resourceVersion = %s, want %s", after.ResourceVersion, before.ResourceVersion)
	}
	if got := published(t, c); len(got) != 0 {
		t.Errorf("published %d objects for a gateway of another class", len(got))
	}
}

func TestReconcileWritesAndTakesBackRouteParentStatus(t *testing.T) {
	t.Parallel()

	foreign := gatewayv1.RouteParentStatus{
		ParentRef:      parentRef("edge"),
		ControllerName: otherController,
		Conditions:     []metav1.Condition{theirs()},
	}
	otherGateway := gatewayv1.RouteParentStatus{
		ParentRef:      parentRef("other"),
		ControllerName: ControllerName,
		Conditions: []metav1.Condition{{
			Type: string(gatewayv1.RouteConditionAccepted), Status: metav1.ConditionTrue,
			Reason: string(gatewayv1.RouteReasonAccepted), ObservedGeneration: 1, LastTransitionTime: metav1.Unix(0, 0),
		}},
	}
	route := testRoute(testRouteName, parentRef("edge"), parentRef("other"))
	route.Status.Parents = []gatewayv1.RouteParentStatus{foreign, otherGateway}
	c := workloadClient(t, interceptor.Funcs{}, testGateway(), route)
	tr := &translation{}

	mustReconcileGateway(t, c, tr)

	parents := storedRoute(t, c).Status.Parents
	if len(parents) != 3 {
		t.Fatalf("parents = %+v, want the two found and one for the gateway", parents)
	}
	if !equality.Semantic.DeepEqual(parents[0], foreign) || !equality.Semantic.DeepEqual(parents[1], otherGateway) {
		t.Errorf("parents kept = %+v, want them as found and in place", parents[:2])
	}
	ours := parents[2]
	if ours.ControllerName != ControllerName || !equality.Semantic.DeepEqual(ours.ParentRef, parentRef("edge")) {
		t.Errorf("parent written = %+v, want this controller's for edge", ours)
	}
	requireCondition(t, ours.Conditions, string(gatewayv1.RouteConditionAccepted), metav1.ConditionTrue,
		string(gatewayv1.RouteReasonAccepted), 1)

	// the route stops naming the gateway
	route = storedRoute(t, c)
	route.Spec.ParentRefs = []gatewayv1.ParentReference{parentRef("other")}
	route.Generation = 2
	if err := c.Update(t.Context(), route); err != nil {
		t.Fatalf("update route: %v", err)
	}
	mustReconcileGateway(t, c, tr)

	parents = storedRoute(t, c).Status.Parents
	if want := []gatewayv1.RouteParentStatus{foreign, otherGateway}; !equality.Semantic.DeepEqual(parents, want) {
		t.Errorf("parents = %+v, want only the ones the gateway did not write: %+v", parents, want)
	}
	if len(tr.input.Routes) != 0 {
		t.Errorf("attached %d routes after the only one stopped naming the gateway", len(tr.input.Routes))
	}
}

// a config the gateway published under a name its mount layout no longer
// gives, as before config names carried the layout, goes once the deployment
// that mounted it has rolled out, and is looked at again until then
func TestReconcilePrunesTheConfigMapOfAnEarlierLayout(t *testing.T) {
	t.Parallel()

	earlier := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: testWorkload + "-config", Namespace: testNamespace,
		Labels: map[string]string{managedByLabel: managedByValue},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: gatewayv1.GroupVersion.String(), Kind: kindGateway, Name: testGatewayKey.Name,
			UID: "edge-uid", Controller: new(true), BlockOwnerDeletion: new(true),
		}},
	}}
	c := workloadClient(t, interceptor.Funcs{}, testGateway(), earlier)
	key := client.ObjectKeyFromObject(earlier)

	// the deployment that mounts the current config has not rolled out
	if result := mustReconcileGateway(t, c, &translation{}); result.RequeueAfter != prunePoll {
		t.Errorf("requeue after %s, want %s while the earlier configmap is kept", result.RequeueAfter, prunePoll)
	}
	if err := c.Get(t.Context(), key, &corev1.ConfigMap{}); err != nil {
		t.Fatalf("the earlier configmap before the rollout: %v", err)
	}

	markReady(t, c)
	mustReconcileGateway(t, c, &translation{})
	if err := c.Get(t.Context(), key, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Errorf("the earlier configmap after the rollout: %v, want it gone", err)
	}
	if got := published(t, c); len(got) != 3 {
		t.Errorf("published %d objects after the prune, want a configmap, a deployment and a service", len(got))
	}
}

func TestReconcileRefusesANameAnotherOwnerHolds(t *testing.T) {
	t.Parallel()

	var writes sent
	configName := testConfigKey(t).Name
	c := workloadClient(t, writes.funcs(), testGateway(),
		controlledByProxy(&corev1.ConfigMap{}, configName),
		controlledByProxy(&appsv1.Deployment{}, testWorkload),
		controlledByProxy(&corev1.Service{}, testWorkload))
	versions := map[string]string{}
	for _, obj := range published(t, c) {
		versions[objectKey(obj)] = obj.GetResourceVersion()
	}

	result := mustReconcileGateway(t, c, &translation{})

	// the gateway is valid; what it needs cannot be created
	programmed := requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonNoResources,
		gatewayv1.ListenerReasonPending)
	if want := fmt.Sprintf(`ConfigMap %q exists and is controlled by Proxy "edge-praxis"`, configName); !strings.Contains(programmed.Message, want) {
		t.Errorf("message = %q, want it to name the holder: %s", programmed.Message, want)
	}
	if result.RequeueAfter != clashPoll {
		t.Errorf("requeue after %s, want %s: no watch reports the name coming free", result.RequeueAfter, clashPoll)
	}
	if writes.creates != 0 || writes.updates != 0 || writes.deletes != 0 {
		t.Errorf("sent %+v to objects another owner holds", writes)
	}
	for _, obj := range published(t, c) {
		if obj.GetResourceVersion() != versions[objectKey(obj)] {
			t.Errorf("%s was written to", objectKey(obj))
		}
	}
}

// the publisher checks the families only of a service the gateway controls,
// so a foreign service whose families differ is reported as held, not as a
// family change the gateway's owner could undo by deleting it.
func TestReconcileReportsAForeignServiceWithOtherFamiliesAsHeld(t *testing.T) {
	t.Parallel()

	service := controlledByProxy(&corev1.Service{}, testWorkload)
	service.Spec.IPFamilies = []corev1.IPFamily{corev1.IPv6Protocol}
	c := workloadClient(t, interceptor.Funcs{}, testGateway(), service)

	mustReconcileGateway(t, c, &translation{})

	programmed := requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonNoResources,
		gatewayv1.ListenerReasonPending)
	if want := `Service "edge-praxis" exists and is controlled by Proxy`; !strings.Contains(programmed.Message, want) {
		t.Errorf("message = %q, want %s", programmed.Message, want)
	}
}

func TestReconcileTakesBackWhatADeletedGatewayLeft(t *testing.T) {
	t.Parallel()

	var writes sent
	c := workloadClient(t, writes.funcs(), testGateway(), testRoute(testRouteName, parentRef("edge")))
	tr := &translation{}
	mustReconcileGateway(t, c, tr)
	versions := map[string]string{}
	for _, obj := range published(t, c) {
		versions[objectKey(obj)] = obj.GetResourceVersion()
	}

	if err := c.Delete(t.Context(), storedGateway(t, c)); err != nil {
		t.Fatalf("delete gateway: %v", err)
	}
	writes = sent{}
	mustReconcileGateway(t, c, tr)

	if got := published(t, c); len(got) != 0 {
		t.Errorf("%d published objects outlived the gateway", len(got))
	}
	if writes.deletes != 3 {
		t.Errorf("sent %d deletes, want one for each published object", writes.deletes)
	}
	// each delete is of the object as it was read
	for key, version := range versions {
		precondition := writes.deleted[key]
		if precondition.UID == nil || precondition.ResourceVersion == nil || *precondition.ResourceVersion != version {
			t.Errorf("delete of %s carried %+v, want its uid and resourceVersion %s", key, precondition, version)
		}
	}
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 0 {
		t.Errorf("parents = %+v after the gateway went", parents)
	}
}

// the garbage collector removes a deleted gateway's objects as its deletion
// asks, so the controller only takes back the route statuses while it goes.
func TestReconcileLeavesAGoingGatewaysObjectsToTheGarbageCollector(t *testing.T) {
	t.Parallel()

	gateway := testGateway(func(gateway *gatewayv1.Gateway) {
		gateway.Finalizers = []string{"example.net/hold"}
	})
	c := workloadClient(t, interceptor.Funcs{}, gateway, testRoute(testRouteName, parentRef("edge")))
	tr := &translation{}
	mustReconcileGateway(t, c, tr)

	if err := c.Delete(t.Context(), storedGateway(t, c)); err != nil {
		t.Fatalf("delete gateway: %v", err)
	}
	tr.input = nil
	mustReconcileGateway(t, c, tr)

	if got := published(t, c); len(got) != 3 {
		t.Errorf("%d published objects left, want all three for the garbage collector", len(got))
	}
	if tr.input != nil {
		t.Error("attached a gateway on its way out")
	}
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 0 {
		t.Errorf("parents = %+v while the gateway goes", parents)
	}
}

// nothing can be created in a namespace being deleted, which takes the
// gateway and what it published with it
func TestReconcilePublishesNothingInANamespaceBeingDeleted(t *testing.T) {
	t.Parallel()

	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: testNamespace, Finalizers: []string{"kubernetes"}, DeletionTimestamp: new(metav1.Now()),
	}}
	var writes sent
	route := testRoute(testRouteName, parentRef("edge"))
	route.Status.Parents = []gatewayv1.RouteParentStatus{{
		ParentRef: parentRef("edge"), ControllerName: ControllerName,
		Conditions: []metav1.Condition{condition(string(gatewayv1.RouteConditionAccepted), metav1.ConditionTrue, "Accepted")},
	}}
	c := workloadClient(t, writes.funcs(), namespace, testGateway(), route)
	tr := &translation{}

	mustReconcileGateway(t, c, tr)

	if tr.input != nil || writes.creates+writes.updates+writes.deletes != 0 {
		t.Errorf("attached %v and sent %+v for a gateway whose namespace is being deleted", tr.input != nil, writes)
	}
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 0 {
		t.Errorf("parents = %+v while the gateway goes", parents)
	}
}

func TestReconcileTakesBackWhatAGatewayLeftWhenItMovesClass(t *testing.T) {
	t.Parallel()

	class := testClass(otherController)
	class.Name = "other"
	c := workloadClient(t, interceptor.Funcs{}, class, testGateway(), testRoute(testRouteName, parentRef("edge")))
	tr := &translation{}
	mustReconcileGateway(t, c, tr)

	gateway := storedGateway(t, c)
	gateway.Spec.GatewayClassName = "other"
	if err := c.Update(t.Context(), gateway); err != nil {
		t.Fatalf("move the gateway to another class: %v", err)
	}
	moved := storedGateway(t, c)
	mustReconcileGateway(t, c, tr)

	if got := published(t, c); len(got) != 0 {
		t.Errorf("%d published objects outlived the move", len(got))
	}
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 0 {
		t.Errorf("parents = %+v after the gateway moved", parents)
	}
	// its conditions are the new controller's to write now
	if after := storedGateway(t, c); after.ResourceVersion != moved.ResourceVersion {
		t.Errorf("wrote to the gateway after it moved class")
	}
}

// mountedConfig is the config configmap the deployment of that name mounts.
func mountedConfig(t *testing.T, c client.Client, workload string) *corev1.ConfigMap {
	t.Helper()

	deploy := stored(t, c, &appsv1.Deployment{}, types.NamespacedName{Namespace: testNamespace, Name: workload})
	for _, volume := range deploy.Spec.Template.Spec.Volumes {
		if volume.ConfigMap != nil && strings.HasPrefix(volume.ConfigMap.Name, workload+"-config-") {
			return stored(t, c, &corev1.ConfigMap{}, types.NamespacedName{Namespace: testNamespace, Name: volume.ConfigMap.Name})
		}
	}
	t.Fatalf("deployment %s mounts no config configmap", workload)
	return nil
}

// a gateway moved to another class of this controller is published under that
// class's name, and what it published under the old one goes, each object as
// it was read. what it does not control stays.
func TestReconcileTakesBackTheOldWorkloadWhenAGatewayMovesToAnotherOfItsClasses(t *testing.T) {
	t.Parallel()

	gateway, tr := testGateway(), &translation{}
	// the old workload's name starts with the new one's
	gateway.Spec.GatewayClassName = "praxis-internal"
	internal := testClass(ControllerName)
	internal.Name = "praxis-internal"
	// what an earlier gateway of the same name left for the garbage collector,
	// which the owner index finds by that name
	earlier := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "edge-retired", Namespace: testNamespace,
		Labels: map[string]string{managedByLabel: managedByValue},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: gatewayv1.GroupVersion.String(), Kind: kindGateway, Name: testGatewayKey.Name,
			UID: "earlier-uid", Controller: new(true), BlockOwnerDeletion: new(true),
		}},
	}}
	var writes sent
	c := workloadClient(t, writes.funcs(), internal, gateway, earlier)
	mustReconcileGateway(t, c, tr)
	old := types.NamespacedName{Namespace: testNamespace, Name: testWorkload + "-internal"}
	left := []client.Object{
		mountedConfig(t, c, old.Name), stored(t, c, &appsv1.Deployment{}, old), stored(t, c, &corev1.Service{}, old),
	}
	earlier = stored(t, c, &appsv1.Deployment{}, client.ObjectKeyFromObject(earlier))

	moved := storedGateway(t, c)
	moved.Spec.GatewayClassName = "praxis"
	if err := c.Update(t.Context(), moved); err != nil {
		t.Fatalf("move the gateway: %v", err)
	}
	writes = sent{}
	mustReconcileGateway(t, c, tr)

	mountedConfig(t, c, testWorkload)
	stored(t, c, &corev1.Service{}, testWorkloadKey)
	if writes.deletes != len(left) {
		t.Errorf("sent %d deletes, want one for each object of the old workload", writes.deletes)
	}
	for _, obj := range left {
		key, version := objectKey(obj), obj.GetResourceVersion()
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); !apierrors.IsNotFound(err) {
			t.Errorf("get %s = %v after the move, want it gone", key, err)
		}
		if precondition := writes.deleted[key]; precondition.UID == nil || precondition.ResourceVersion == nil ||
			*precondition.ResourceVersion != version {
			t.Errorf("delete of %s carried %+v, want its uid and resourceVersion %s", key, precondition, version)
		}
	}
	if got := stored(t, c, &appsv1.Deployment{}, client.ObjectKeyFromObject(earlier)); got.ResourceVersion != earlier.ResourceVersion {
		t.Error("wrote to what an earlier gateway of the same name left")
	}

	// nothing has changed since, so a further pass has nothing to send
	writes = sent{}
	mustReconcileGateway(t, c, tr)
	if writes.total() != 0 {
		t.Errorf("an unchanged pass sent %+v", writes)
	}
}

// what a gateway published under its old class goes on serving until the
// workload of its new class is published, whatever stops that
func TestReconcileKeepsTheOldWorkloadUntilTheNewOneIsPublished(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// in the cluster before the gateway moves
		objects []client.Object
		funcs   interceptor.Funcs
		wantErr bool
	}{
		{
			name:    "another owner holds the new name",
			objects: []client.Object{controlledByProxy(&appsv1.Deployment{}, testWorkload)},
		},
		{
			name: "a write to the new workload fails",
			funcs: interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*appsv1.Deployment); ok && obj.GetName() == testWorkload {
						return apierrors.NewServiceUnavailable("etcd is unavailable")
					}
					return c.Create(ctx, obj, opts...)
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			internal := testClass(ControllerName)
			internal.Name = "praxis-internal"
			gateway := testGateway(func(gateway *gatewayv1.Gateway) { gateway.Spec.GatewayClassName = "praxis-internal" })
			c := workloadClient(t, tt.funcs, append([]client.Object{internal, gateway}, tt.objects...)...)
			tr := &translation{}
			mustReconcileGateway(t, c, tr)
			old := types.NamespacedName{Namespace: testNamespace, Name: testWorkload + "-internal"}
			left := []client.Object{
				mountedConfig(t, c, old.Name), stored(t, c, &appsv1.Deployment{}, old), stored(t, c, &corev1.Service{}, old),
			}

			moved := storedGateway(t, c)
			moved.Spec.GatewayClassName = "praxis"
			if err := c.Update(t.Context(), moved); err != nil {
				t.Fatalf("move the gateway: %v", err)
			}
			if _, err := reconcileGateway(t, c, tr); (err != nil) != tt.wantErr {
				t.Fatalf("Reconcile() error = %v, want an error: %t", err, tt.wantErr)
			}

			for _, obj := range left {
				key, version := objectKey(obj), obj.GetResourceVersion()
				if err := c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); err != nil || obj.GetResourceVersion() != version {
					t.Errorf("get %s = %v, resourceVersion %s, want it as it was at %s", key, err, obj.GetResourceVersion(), version)
				}
			}
		})
	}
}

// the controller does not provision gateways of a class it does not accept,
// so one is left as if it had moved to another class, and told why.
func TestReconcileServesNoGatewayOfAClassItDoesNotAccept(t *testing.T) {
	t.Parallel()

	var writes sent
	c := workloadClient(t, writes.funcs(), testGateway(), testRoute(testRouteName, parentRef("edge")))
	tr := &translation{}
	mustReconcileGateway(t, c, tr)

	setParameters := func(ref *gatewayv1.ParametersReference) {
		t.Helper()
		class := stored(t, c, &gatewayv1.GatewayClass{}, types.NamespacedName{Name: "praxis"})
		class.Spec.ParametersRef = ref
		if err := c.Update(t.Context(), class); err != nil {
			t.Fatalf("update class: %v", err)
		}
	}
	setParameters(parametersRef())
	tr.input = nil
	mustReconcileGateway(t, c, tr)

	if tr.input != nil {
		t.Error("attached a gateway of a class the controller does not accept")
	}
	if got := published(t, c); len(got) != 0 {
		t.Errorf("%d published objects outlived the class's acceptance", len(got))
	}
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 0 {
		t.Errorf("parents = %+v for a gateway that is not served", parents)
	}
	gateway := storedGateway(t, c)
	accepted := requireCondition(t, gateway.Status.Conditions, string(gatewayv1.GatewayConditionAccepted),
		metav1.ConditionFalse, string(gatewayv1.GatewayReasonInvalid), 1)
	if want := `GatewayClass "praxis" is not accepted: spec.parametersRef is set`; !strings.Contains(accepted.Message, want) {
		t.Errorf("message = %q, want %s", accepted.Message, want)
	}
	requireProgrammed(t, gateway, metav1.ConditionFalse, gatewayv1.GatewayReasonInvalid, gatewayv1.ListenerReasonInvalid)

	// told once, it has nothing more to send
	writes = sent{}
	mustReconcileGateway(t, c, tr)
	if writes.total() != 0 {
		t.Errorf("a further pass sent %+v", writes)
	}

	// accepted again, it is served again
	setParameters(nil)
	mustReconcileGateway(t, c, tr)
	if got := published(t, c); len(got) != 3 {
		t.Errorf("published %d objects once the class is accepted again, want 3", len(got))
	}
	requireCondition(t, storedGateway(t, c).Status.Conditions, string(gatewayv1.GatewayConditionAccepted),
		metav1.ConditionTrue, string(gatewayv1.GatewayReasonAccepted), 1)
	if parents := storedRoute(t, c).Status.Parents; len(parents) != 1 {
		t.Errorf("parents = %+v once the class is accepted again", parents)
	}
}

func TestReconcileReportsTheRulesCompileLeavesOut(t *testing.T) {
	t.Parallel()

	c := workloadClient(t, interceptor.Funcs{}, testGateway(), testRoute(testRouteName, parentRef("edge")))
	unserved := []compile.Unserved{{
		Listener: "http",
		Source:   ir.RuleSource{Namespace: testNamespace, Name: testRouteName, Index: 0},
		Message:  "query parameter matches are not supported",
	}}
	compiled := compiledListener(testImage)
	compiled.Unserved = unserved
	tr := &translation{compiled: compiled}

	mustReconcileGateway(t, c, tr)

	if !reflect.DeepEqual(tr.unserved, unserved) {
		t.Errorf("MarkUnserved got %+v, want %+v", tr.unserved, unserved)
	}
	// marked before the route status is written
	parents := storedRoute(t, c).Status.Parents
	if len(parents) != 1 {
		t.Fatalf("parents = %+v, want one", parents)
	}
	requireCondition(t, parents[0].Conditions, string(gatewayv1.RouteConditionResolvedRefs), metav1.ConditionFalse,
		string(gatewayv1.RouteReasonUnsupportedValue), 1)
}

func TestReconcileReportsACompileFailureAndKeepsWhatServes(t *testing.T) {
	t.Parallel()

	var writes sent
	c := workloadClient(t, writes.funcs(), testGateway())
	tr := &translation{}
	mustReconcileGateway(t, c, tr)

	tr.compileErr = errors.New("too many ports")
	writes = sent{}
	result, err := reconcileGateway(t, c, tr)
	if err != nil || result.RequeueAfter != 0 {
		t.Fatalf("Reconcile() = %+v, %v, want neither a retry nor an error: the same input fails the same way", result, err)
	}

	programmed := requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonInvalid,
		gatewayv1.ListenerReasonInvalid)
	if !strings.Contains(programmed.Message, "too many ports") {
		t.Errorf("message = %q, want the compile error", programmed.Message)
	}
	if writes.creates != 0 || writes.updates != 0 || writes.deletes != 0 {
		t.Errorf("sent %+v to the published workload, which goes on serving", writes)
	}
}

func TestReconcileReturnsAnAttachFailure(t *testing.T) {
	t.Parallel()

	var writes sent
	c := workloadClient(t, writes.funcs(), testGateway())
	failure := errors.New("attach failed")

	if _, err := reconcileGateway(t, c, &translation{attachErr: failure}); !errors.Is(err, failure) {
		t.Fatalf("Reconcile() error = %v, want %v", err, failure)
	}
	if writes.total() != 0 {
		t.Errorf("sent %+v with nothing attached", writes)
	}
}

func TestReconcileTakesDownTheWorkloadWhenNothingIsServed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// attached changes what attach returns
		attached func(*attach.Output)
		message  string
	}{
		{
			name:     "attach serves no listener",
			attached: func(out *attach.Output) { out.Gateway.Ports = nil },
			message:  "No listener can be served",
		},
		{
			name:    "no valid listener compiles",
			message: "No valid listener compiles to Praxis configuration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := workloadClient(t, interceptor.Funcs{}, testGateway())
			tr := &translation{}
			mustReconcileGateway(t, c, tr)

			tr.attached, tr.compiled = tt.attached, &compile.Output{}
			mustReconcileGateway(t, c, tr)

			if got := published(t, c); len(got) != 0 {
				t.Errorf("%d published objects serve listeners that are no longer served", len(got))
			}
			programmed := requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonInvalid,
				gatewayv1.ListenerReasonInvalid)
			if !strings.Contains(programmed.Message, tt.message) {
				t.Errorf("message = %q, want %q", programmed.Message, tt.message)
			}
		})
	}
}

// a merge patch replaces each list whole, so a status computed from a read
// that predates another writer's change has to conflict, not land, and the
// conflict is retried rather than reported as a failure.
func TestReconcileGatewayConflictsOnAStaleRead(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// target is the kind whose first status write races another writer's
		target client.Object
		// race is that writer's change, made to a fresh read
		race func(obj client.Object)
		// kept checks the change survived the retry
		kept func(t *testing.T, c client.Client)
	}{
		{
			name:   "gateway",
			target: &gatewayv1.Gateway{},
			race: func(obj client.Object) {
				gateway := obj.(*gatewayv1.Gateway) //nolint:forcetypeassert // target says what it is
				gateway.Status.Conditions = append(gateway.Status.Conditions, theirs())
			},
			kept: func(t *testing.T, c client.Client) {
				t.Helper()
				if got := meta.FindStatusCondition(storedGateway(t, c).Status.Conditions, theirs().Type); got == nil {
					t.Error("another writer's condition was dropped")
				}
			},
		},
		{
			name:   "route",
			target: &gatewayv1.HTTPRoute{},
			race: func(obj client.Object) {
				route := obj.(*gatewayv1.HTTPRoute) //nolint:forcetypeassert // target says what it is
				route.Status.Parents = append(route.Status.Parents, gatewayv1.RouteParentStatus{
					ParentRef: parentRef("theirs"), ControllerName: otherController,
					Conditions: []metav1.Condition{theirs()},
				})
			},
			kept: func(t *testing.T, c client.Client) {
				t.Helper()
				parents := storedRoute(t, c).Status.Parents
				if len(parents) != 2 || parents[0].ControllerName != otherController {
					t.Errorf("parents = %+v, want another writer's entry kept beside this controller's", parents)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raced := false
			c := workloadClient(t, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object,
					patch client.Patch, opts ...client.SubResourcePatchOption,
				) error {
					// the layer writes route status raw, so the kind is what tells
					written, err := apiutil.GVKForObject(obj, c.Scheme())
					if err != nil {
						return err
					}
					target, err := apiutil.GVKForObject(tt.target, c.Scheme())
					if err != nil {
						return err
					}
					if !raced && written == target {
						raced = true
						fresh := tt.target.DeepCopyObject().(client.Object) //nolint:forcetypeassert // a copy of a client.Object
						if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
							return err
						}
						tt.race(fresh)
						if err := c.Status().Update(ctx, fresh); err != nil {
							return err
						}
					}
					return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
				},
			}, testGateway(), testRoute(testRouteName, parentRef("edge")))
			tr := &translation{}

			if result, err := reconcileGateway(t, c, tr); err != nil || result.RequeueAfter != conflictRetry {
				t.Fatalf("Reconcile() = %+v, %v, want a retry after %s and no error", result, err, conflictRetry)
			}
			mustReconcileGateway(t, c, tr)
			tt.kept(t, c)
		})
	}
}

// a write to a published object that loses a race with another writer is
// retried, and not taken for a name some other owner holds.
func TestReconcileRetriesALostWriteToItsOwnObject(t *testing.T) {
	t.Parallel()

	raced := false
	c := workloadClient(t, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, ok := obj.(*appsv1.Deployment); ok && !raced {
				raced = true
				return apierrors.NewConflict(appsv1.Resource("deployments"), obj.GetName(), errors.New("modified"))
			}
			return c.Update(ctx, obj, opts...)
		},
	}, testGateway())
	tr := &translation{}
	mustReconcileGateway(t, c, tr)

	// a spec change makes the next pass update the deployment, which races
	compiled := compiledListener(testImage)
	compiled.Spec.Replicas = new(int32(2))
	tr.compiled = compiled
	if result, err := reconcileGateway(t, c, tr); err != nil || result.RequeueAfter != conflictRetry {
		t.Fatalf("Reconcile() = %+v, %v, want a retry after %s and no error", result, err, conflictRetry)
	}
	// a lost race is no failed write, so status says what it said before
	requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonPending,
		gatewayv1.ListenerReasonPending)
	mustReconcileGateway(t, c, tr)

	if replicas := *stored(t, c, &appsv1.Deployment{}, testWorkloadKey).Spec.Replicas; replicas != 2 {
		t.Errorf("replicas = %d after the retry, want 2", replicas)
	}
	requireProgrammed(t, storedGateway(t, c), metav1.ConditionFalse, gatewayv1.GatewayReasonPending,
		gatewayv1.ListenerReasonPending)
}
