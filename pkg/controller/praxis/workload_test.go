package praxis

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// nonProxyWorkload returns a workload owned by a ServiceAccount, which stands in for any owner kind other than Proxy.
func nonProxyWorkload() (*Workload, *corev1.ServiceAccount) {
	owner := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "owner", Namespace: "default", UID: "owner-uid"},
	}
	return &Workload{
		Owner:     owner,
		Name:      "edge",
		Namespace: owner.Namespace,
		Labels:    map[string]string{"app.kubernetes.io/instance": "edge"},
		Spec:      &guardTestProxy().Spec,
	}, owner
}

// TestWorkloadPublisher_NonProxyOwner runs every step for an owner that is not a Proxy.
func TestWorkloadPublisher_NonProxyOwner(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	workload, owner := nonProxyWorkload()
	cl := proxyTestClientBuilder(scheme).WithObjects(owner).Build()
	publisher := &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}

	if problems := workload.Validate(); len(problems) > 0 {
		t.Fatalf("validate: %v", problems)
	}
	rendered, renderErr, err := publisher.Render(ctx, workload)
	if renderErr != nil || err != nil {
		t.Fatalf("render: %v, %v", renderErr, err)
	}
	if unresolved := publisher.ResolveReferences(ctx, workload, rendered); len(unresolved) > 0 {
		t.Fatalf("resolve references: %v", unresolved)
	}
	if conflict, err := publisher.ServiceFamilyConflict(ctx, workload); conflict != nil || err != nil {
		t.Fatalf("service family conflict: %v, %v", conflict, err)
	}
	if published, err := publisher.Publish(ctx, workload, rendered); err != nil || published.PrunePending {
		t.Fatalf("publish = %+v, %v, want nothing left to prune", published, err)
	}

	key := types.NamespacedName{Namespace: "default", Name: "edge"}
	configMap := fetchConfigMap(t, cl, publishedConfigName(t, workload, rendered))
	deploy := &appsv1.Deployment{}
	if err := cl.Get(ctx, key, deploy); err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	svc := &corev1.Service{}
	if err := cl.Get(ctx, key, svc); err != nil {
		t.Fatalf("get service: %v", err)
	}

	for _, obj := range []client.Object{configMap, deploy, svc} {
		ref := metav1.GetControllerOf(obj)
		if ref == nil || ref.Kind != "ServiceAccount" || ref.UID != owner.UID {
			t.Errorf("%T controller owner = %+v, want the workload's owner", obj, ref)
		}
	}
	if configMap.Data[configFileName] != rendered.config.Config {
		t.Errorf("published config = %q, want the rendered config", configMap.Data[configFileName])
	}
	if !reflect.DeepEqual(deploy.Spec.Selector.MatchLabels, workload.Labels) {
		t.Errorf("deployment selector = %v, want %v", deploy.Spec.Selector.MatchLabels, workload.Labels)
	}
	if !reflect.DeepEqual(deploy.Spec.Template.Labels, workload.Labels) {
		t.Errorf("pod labels = %v, want %v", deploy.Spec.Template.Labels, workload.Labels)
	}
	if !reflect.DeepEqual(svc.Spec.Selector, workload.Labels) {
		t.Errorf("service selector = %v, want %v", svc.Spec.Selector, workload.Labels)
	}
}

// TestWorkloadPublisher_FindingsAndFailedReads pins which result reports a spec problem and which a failed read.
func TestWorkloadPublisher_FindingsAndFailedReads(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	readFailed := errors.New("read failed")
	// failing returns a publisher whose reads of the given kind fail
	failing := func(kind client.Object) *WorkloadPublisher {
		cl := proxyTestClientBuilder(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if reflect.TypeOf(obj) == reflect.TypeOf(kind) {
					return readFailed
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		return &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}
	}
	workload, _ := nonProxyWorkload()

	rendered, renderErr, err := failing(&corev1.Service{}).Render(ctx, workload)
	if rendered != nil || renderErr != nil || !errors.Is(err, readFailed) {
		t.Errorf("render with a failed read = %v, %v, %v, want only the error", rendered, renderErr, err)
	}
	conflict, err := failing(&corev1.Service{}).ServiceFamilyConflict(ctx, workload)
	if conflict != nil || !errors.Is(err, readFailed) {
		t.Errorf("service family conflict with a failed read = %v, %v, want only the error", conflict, err)
	}

	// a reserved key in an inline filter's config does not render
	workload.Spec.FilterChains[0].Filters[0].InlineFilter.Config = &runtime.RawExtension{Raw: []byte(`{"filter":"other"}`)}
	working := &WorkloadPublisher{Client: proxyTestClientBuilder(scheme).Build(), Scheme: scheme}
	rendered, renderErr, err = working.Render(ctx, workload)
	if rendered != nil || renderErr == nil || err != nil {
		t.Errorf("render of a spec that does not render = %v, %v, %v, want only the render error", rendered, renderErr, err)
	}
}

// publishedConfigName returns the name Publish gives the rendered workload's config ConfigMap, which carries its mount layout.
func publishedConfigName(t *testing.T, workload *Workload, rendered *RenderedWorkload) string {
	t.Helper()
	layoutKey, err := mountLayoutKey(rendered.config.Projections, slices.Collect(maps.Keys(rendered.config.PolicyDocuments)),
		workload.Spec.ServiceAccountName, rendered.config.TokenProjections)
	if err != nil {
		t.Fatalf("mount layout key: %v", err)
	}
	return configMapName(workload, layoutKey)
}

// TestWorkload_ValidateWithoutSpec reports a workload without a spec, as the zero Workload is, rather than panicking.
func TestWorkload_ValidateWithoutSpec(t *testing.T) {
	t.Parallel()

	for _, workload := range []*Workload{
		{},
	} {
		if got, want := workload.Validate(), []string{"spec: required"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Validate() = %q, want %q", got, want)
		}
	}
}
