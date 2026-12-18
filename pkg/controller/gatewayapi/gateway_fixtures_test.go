package gatewayapi

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// readsChecked fails a test whose reconciler reads a gateway api kind the
// way a manager would not serve it from the raw informers: typed from the
// cache, which starts a second informer beside the raw one, or through the
// client, whose unstructured reads go to the apiserver.
type readsChecked struct {
	client.Client
	t *testing.T
	// whether this stands for the manager's cache rather than its client
	cache bool
}

func (r readsChecked) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	r.check(obj)
	return r.Client.Get(ctx, key, obj, opts...)
}

func (r readsChecked) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	r.check(list)
	return r.Client.List(ctx, list, opts...)
}

func (r readsChecked) check(obj runtime.Object) {
	r.t.Helper()

	kind, err := apiutil.GVKForObject(obj, r.Scheme())
	if err != nil || kind.Group != gatewayv1.GroupName {
		return
	}
	_, isRaw := obj.(runtime.Unstructured)
	switch {
	case !r.cache:
		r.t.Errorf("read %s through the manager's client, not its cache", kind.Kind)
	case !isRaw:
		r.t.Errorf("read %s typed, beside the raw informer", kind.Kind)
	}
}
