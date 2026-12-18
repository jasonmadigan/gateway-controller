package gatewayapi

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// the layer watches and reads the gateway api kinds raw, not as its types: a
// CRD newer than them can carry a field they do not know, which decoding into
// them drops without a word. raw objects are
// read from the manager's cache, never through its client, whose unstructured
// reads go to the apiserver.
var (
	gatewayClassKind = schema.GroupVersion(gatewayv1.GroupVersion).WithKind("GatewayClass")
)

// raw returns an empty object of the kind, to read one into.
func raw(kind schema.GroupVersionKind) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(kind)
	return obj
}

// decode converts a raw object into the layer's type.
func decode[T any, PT interface {
	*T
	client.Object
}](obj *unstructured.Unstructured) (PT, error) {
	typed := PT(new(T))
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.UnstructuredContent(), typed); err != nil {
		return nil, fmt.Errorf("read %s %s: %w", obj.GetKind(), client.ObjectKeyFromObject(obj), err)
	}
	return typed, nil
}

// decodeLoose reads a raw object as the layer's type, for what decides only
// which objects to look at.
func decodeLoose[T any, PT interface {
	*T
	client.Object
}](obj client.Object) (PT, bool) {
	rawObj, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, false
	}
	decoded, err := decode[T, PT](rawObj)
	return decoded, err == nil
}
