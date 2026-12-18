package attach

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The names the conformance suite uses.
const (
	infraNS = "gateway-conformance-infra"

	gatewayGeneration = 3

	// the suite's certificate Secrets
	infraCertificate = "tls-validity-checks-certificate"
)

// cluster is the objects a reconciler would find.
type cluster struct {
	gateways []*gatewayv1.Gateway
}

// add creates objects, or replaces those of the same kind and name.
func (c *cluster) add(objects ...any) *cluster {
	for _, object := range objects {
		switch typed := object.(type) {
		case *gatewayv1.Gateway:
			c.gateways = replace(c.gateways, typed)
		default:
			panic(fmt.Sprintf("cluster cannot hold a %T", object))
		}
	}
	return c
}

func position[Object metav1.Object](objects []Object, object Object) int {
	for at, existing := range objects {
		if existing.GetNamespace() == object.GetNamespace() && existing.GetName() == object.GetName() {
			return at
		}
	}
	return -1
}

func replace[Object metav1.Object](objects []Object, object Object) []Object {
	if at := position(objects, object); at >= 0 {
		objects[at] = object
		return objects
	}
	return append(objects, object)
}

// input gathers what a reconciler hands over for one Gateway.
func (c *cluster) input(name string) *Input {
	in := &Input{}
	for _, gateway := range c.gateways {
		if gateway.Name == name {
			in.Gateway = gateway
		}
	}
	if in.Gateway == nil {
		panic("cluster has no Gateway " + name)
	}
	return in
}

// conformanceBase transcribes what the suite's base/manifests.yaml leaves
// in the cluster.
func conformanceBase() *cluster {
	infraHTTPS := certificateRef(infraCertificate, infraNS)
	return new(cluster).add(
		gateway("same-namespace",
			listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromSame)),
		gateway("same-namespace-with-https-listener",
			listener("https", gatewayv1.HTTPSProtocolType, 443, gatewayv1.NamespacesFromSame, infraHTTPS),
			listener("https-with-hostname", gatewayv1.HTTPSProtocolType, 443,
				gatewayv1.Hostname("second-example.org"), gatewayv1.NamespacesFromSame, infraHTTPS),
			listener("https-with-wildcard-hostname", gatewayv1.HTTPSProtocolType, 443,
				gatewayv1.Hostname("*.wildcard.org"), gatewayv1.NamespacesFromSame, infraHTTPS),
			listener("https-with-hostname-matching-wildcard", gatewayv1.HTTPSProtocolType, 443,
				gatewayv1.Hostname("fourth-example.wildcard.org"), gatewayv1.NamespacesFromSame, infraHTTPS)),
		gateway("all-namespaces",
			listener("http", gatewayv1.HTTPProtocolType, 80, gatewayv1.NamespacesFromAll)),
		gateway("backend-namespaces",
			listener("http", gatewayv1.HTTPProtocolType, 80,
				&metav1.LabelSelector{MatchLabels: map[string]string{"gateway-conformance": "backend"}})),
	)
}

func gateway(name string, listeners ...gatewayv1.Listener) *gatewayv1.Gateway {
	return &gatewayv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Namespace: infraNS, Name: name, Generation: gatewayGeneration},
		Spec:       gatewayv1.GatewaySpec{GatewayClassName: "praxis", Listeners: listeners},
	}
}

// listener takes a hostname, where routes may come from, the route kinds
// it names and its certificate references, each by its type.
func listener(name string, protocol gatewayv1.ProtocolType, port int32, parts ...any) gatewayv1.Listener {
	built := gatewayv1.Listener{Name: gatewayv1.SectionName(name), Protocol: protocol, Port: port}
	allowed := func() *gatewayv1.AllowedRoutes {
		if built.AllowedRoutes == nil {
			built.AllowedRoutes = &gatewayv1.AllowedRoutes{Namespaces: &gatewayv1.RouteNamespaces{}}
		}
		return built.AllowedRoutes
	}

	for _, part := range parts {
		switch typed := part.(type) {
		case gatewayv1.Hostname:
			built.Hostname = &typed
		case gatewayv1.FromNamespaces:
			allowed().Namespaces.From = &typed
		case *metav1.LabelSelector:
			allowed().Namespaces.From = new(gatewayv1.NamespacesFromSelector)
			allowed().Namespaces.Selector = typed
		case gatewayv1.RouteGroupKind:
			allowed().Kinds = append(allowed().Kinds, typed)
		case gatewayv1.SecretObjectReference:
			if built.TLS == nil {
				// as the apiserver defaults it
				built.TLS = &gatewayv1.ListenerTLSConfig{Mode: new(gatewayv1.TLSModeTerminate)}
			}
			built.TLS.CertificateRefs = append(built.TLS.CertificateRefs, typed)
		default:
			panic(fmt.Sprintf("listener cannot take a %T", part))
		}
	}
	return built
}

// routeKind is a kind in allowedRoutes, without a group as the manifests
// give it.
func routeKind(kind string) gatewayv1.RouteGroupKind {
	return gatewayv1.RouteGroupKind{Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: gatewayv1.Kind(kind)}
}

// certificateRef is a reference as the manifests write it: group and kind
// given, namespace given when not empty.
func certificateRef(name, namespace string) gatewayv1.SecretObjectReference {
	ref := gatewayv1.SecretObjectReference{
		Group: new(gatewayv1.Group("")),
		Kind:  new(gatewayv1.Kind("Secret")),
		Name:  gatewayv1.ObjectName(name),
	}
	if namespace != "" {
		ref.Namespace = new(gatewayv1.Namespace(namespace))
	}
	return ref
}
