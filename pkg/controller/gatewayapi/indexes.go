package gatewayapi

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const (
	// gateways by the name of their class
	indexGatewayClass = ".spec.gatewayClassName"
	// configmaps, deployments and services by the name of the gateway that
	// controls them
	indexOwnerGateway = ".metadata.ownerReferences.gateway"
)

const (
	kindGateway = "Gateway"
	kindService = "Service"
)

// setupIndexes registers the layer's indexes: on the manager's cache for the
// gateway api kinds and the objects the layer publishes.
func setupIndexes(ctx context.Context, shared client.FieldIndexer) error {
	indexes := []struct {
		indexer client.FieldIndexer
		object  client.Object
		field   string
		extract client.IndexerFunc
	}{
		{shared, raw(gatewayKind), indexGatewayClass, gatewayClassKeys},
		{shared, configMapMeta(), indexOwnerGateway, ownerGatewayKeys},
		{shared, &appsv1.Deployment{}, indexOwnerGateway, ownerGatewayKeys},
		{shared, &corev1.Service{}, indexOwnerGateway, ownerGatewayKeys},
	}
	for _, index := range indexes {
		if err := index.indexer.IndexField(ctx, index.object, index.field, index.extract); err != nil {
			// a raw object says its kind, a typed one its type
			what := fmt.Sprintf("%T", index.object)
			if kind := index.object.GetObjectKind().GroupVersionKind().Kind; kind != "" {
				what = kind
			}
			return fmt.Errorf("index %s by %s: %w", what, index.field, err)
		}
	}
	return nil
}

// configMapMeta is a configmap as the manager's cache holds one: its metadata
// alone. a typed read there would start an informer on the contents of every
// configmap in the cluster.
func configMapMeta() *metav1.PartialObjectMetadata {
	obj := &metav1.PartialObjectMetadata{}
	obj.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("ConfigMap"))
	return obj
}

// the indexes of the gateway api kinds, over their raw objects
var (
	gatewayClassKeys = rawIndexer(func(gateway *gatewayv1.Gateway) []string {
		return []string{string(gateway.Spec.GatewayClassName)}
	})
)

// ownerGatewayKeys indexes an object by the gateway that controls it. the
// index holds the name alone: the owner is in the object's namespace.
func ownerGatewayKeys(obj client.Object) []string {
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.Kind != kindGateway {
		return nil
	}
	if group, err := schema.ParseGroupVersion(owner.APIVersion); err != nil || group.Group != gatewayv1.GroupName {
		return nil
	}
	return []string{owner.Name}
}
