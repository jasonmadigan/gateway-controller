package praxis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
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
	if readiness, err := publisher.Readiness(ctx, workload, rendered); err != nil || readiness != (WorkloadReadiness{}) {
		t.Fatalf("readiness before publishing = %+v, %v, want no Deployment found", readiness, err)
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

	readiness, err := publisher.Readiness(ctx, workload, rendered)
	if err != nil {
		t.Fatalf("readiness: %v", err)
	}
	if want := (WorkloadReadiness{DeploymentFound: true, DesiredReplicas: 1}); readiness != want {
		t.Errorf("readiness = %+v, want %+v", readiness, want)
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
	if rendered, renderErr, err = failing(&appsv1.Deployment{}).Render(ctx, workload); renderErr != nil || err != nil {
		t.Fatalf("render: %v, %v", renderErr, err)
	}
	if _, err := failing(&appsv1.Deployment{}).Readiness(ctx, workload, rendered); !errors.Is(err, readFailed) {
		t.Errorf("readiness with a failed read = %v, want the error", err)
	}

	// a reserved key in an inline filter's config does not render
	workload.Spec.FilterChains[0].Filters[0].InlineFilter.Config = &runtime.RawExtension{Raw: []byte(`{"filter":"other"}`)}
	working := &WorkloadPublisher{Client: proxyTestClientBuilder(scheme).Build(), Scheme: scheme}
	rendered, renderErr, err = working.Render(ctx, workload)
	if rendered != nil || renderErr == nil || err != nil {
		t.Errorf("render of a spec that does not render = %v, %v, %v, want only the render error", rendered, renderErr, err)
	}
}

// publishWorkload runs every step up to Publish for a workload that should have no finding.
func publishWorkload(t *testing.T, publisher *WorkloadPublisher, workload *Workload) *RenderedWorkload {
	t.Helper()
	ctx := context.Background()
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
	if _, err := publisher.Publish(ctx, workload, rendered); err != nil {
		t.Fatalf("publish: %v", err)
	}
	return rendered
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

// TestWorkload_ServicePorts publishes a Service port apart from the container port, and leaves the rest of the Service alone.
func TestWorkload_ServicePorts(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	workload, owner := nonProxyWorkload()
	nodePort := praxisv1alpha1.ServiceType(corev1.ServiceTypeNodePort)
	workload.Spec.Service = &praxisv1alpha1.ProxyService{Type: &nodePort}
	workload.Spec.Listeners = []praxisv1alpha1.Listener{
		{Name: "http", Port: 8080, FilterChains: []string{"main"}},
		{Name: "https", Port: 8443, FilterChains: []string{"main"}},
		{Name: "plain", Port: 9000, FilterChains: []string{"main"}},
	}
	workload.ServicePorts = map[string]int32{"http": 80, "https": 443, "plain": 0}

	// the Service as an earlier publication left it, with a node port allocated
	existing := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: workload.Name, Namespace: workload.Namespace},
		Spec: corev1.ServiceSpec{
			Type:  corev1.ServiceTypeNodePort,
			Ports: []corev1.ServicePort{{Name: "http", Port: 8080, TargetPort: intstr.FromString("http"), Protocol: corev1.ProtocolTCP, NodePort: 31234}},
		},
	}
	if err := controllerutil.SetControllerReference(owner, existing, scheme); err != nil {
		t.Fatalf("own the service: %v", err)
	}
	cl := proxyTestClientBuilder(scheme).WithObjects(owner, existing).Build()
	publishWorkload(t, &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}, workload)

	key := types.NamespacedName{Namespace: workload.Namespace, Name: workload.Name}
	svc := &corev1.Service{}
	if err := cl.Get(ctx, key, svc); err != nil {
		t.Fatalf("get service: %v", err)
	}
	wantPorts := []corev1.ServicePort{
		{Name: "http", Port: 80, TargetPort: intstr.FromString("http"), Protocol: corev1.ProtocolTCP, NodePort: 31234},
		{Name: "https", Port: 443, TargetPort: intstr.FromString("https"), Protocol: corev1.ProtocolTCP},
		{Name: "plain", Port: 9000, TargetPort: intstr.FromString("plain"), Protocol: corev1.ProtocolTCP},
	}
	if !reflect.DeepEqual(svc.Spec.Ports, wantPorts) {
		t.Errorf("service ports = %+v, want %+v", svc.Spec.Ports, wantPorts)
	}
	if svc.Spec.Type != corev1.ServiceTypeNodePort || !reflect.DeepEqual(svc.Spec.IPFamilies, []corev1.IPFamily{corev1.IPv4Protocol}) {
		t.Errorf("service type and families = %s %v, want what the spec alone gives", svc.Spec.Type, svc.Spec.IPFamilies)
	}

	deploy := &appsv1.Deployment{}
	if err := cl.Get(ctx, key, deploy); err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	containerPorts := map[string]int32{}
	for _, port := range deploy.Spec.Template.Spec.Containers[0].Ports {
		containerPorts[port.Name] = port.ContainerPort
	}
	if want := map[string]int32{"http": 8080, "https": 8443, "plain": 9000, "readiness": 19902}; !reflect.DeepEqual(containerPorts, want) {
		t.Errorf("container ports = %v, want %v", containerPorts, want)
	}
}

// TestWorkload_ValidateWithoutSpec reports a workload without a spec, as the zero Workload is, rather than panicking.
func TestWorkload_ValidateWithoutSpec(t *testing.T) {
	t.Parallel()

	for _, workload := range []*Workload{
		{},
		{ServicePorts: map[string]int32{"http": 80}},
	} {
		if got, want := workload.Validate(), []string{"spec: required"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Validate() = %q, want %q", got, want)
		}
	}
}

// TestWorkload_ServicePortFindings pins what Validate reports for Service ports, and that it reports nothing new without any.
func TestWorkload_ServicePortFindings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		sharedPort bool // a third listener on the second one's port
		ports      map[string]int32
		want       []string
	}{
		{name: "none set, though two listeners share a port", sharedPort: true},
		{name: "apart from the container ports", ports: map[string]int32{"http": 80, "https": 443}},
		{name: "zero keeps the listener's port", ports: map[string]int32{"http": 0}},
		{name: "unknown listener", ports: map[string]int32{"nope": 80, "also": 81}, want: []string{
			`service port for "also": no such listener`,
			`service port for "nope": no such listener`,
		}},
		{name: "out of range", ports: map[string]int32{"http": 65536, "https": -1}, want: []string{
			`listener "http": service port 65536 is out of range`,
			`listener "https": service port -1 is out of range`,
		}},
		{name: "taken by another listener's choice", ports: map[string]int32{"http": 443, "https": 443}, want: []string{
			`listener "https": service port 443 is already taken by listener "http"`,
		}},
		{name: "taken by another listener's own port", ports: map[string]int32{"http": 8443}, want: []string{
			`listener "https": service port 8443 is already taken by listener "http"`,
		}},
		{name: "set, and two listeners share a port", sharedPort: true, ports: map[string]int32{"http": 80}, want: []string{
			`listener "same": service port 8443 is already taken by listener "https"`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workload, _ := nonProxyWorkload()
			workload.Spec.Listeners = []praxisv1alpha1.Listener{
				{Name: "http", Port: 8080, FilterChains: []string{"main"}},
				{Name: "https", Port: 8443, FilterChains: []string{"main"}},
			}
			if tc.sharedPort {
				workload.Spec.Listeners = append(workload.Spec.Listeners, praxisv1alpha1.Listener{Name: "same", Port: 8443, FilterChains: []string{"main"}})
			}
			workload.ServicePorts = tc.ports
			if got := workload.Validate(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Validate() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWorkload_ExtraLabels labels the three published objects, and neither a selector nor the pods.
func TestWorkload_ExtraLabels(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	workload, owner := nonProxyWorkload()
	workload.ExtraLabels = map[string]string{
		"gateway.networking.k8s.io/gateway-name": "edge",
		managedByLabel:                           "someone-else",
	}
	rendered, renderErr, err := (&WorkloadPublisher{Client: proxyTestClientBuilder(scheme).Build(), Scheme: scheme}).Render(ctx, workload)
	if renderErr != nil || err != nil {
		t.Fatalf("render: %v, %v", renderErr, err)
	}
	configName := publishedConfigName(t, workload, rendered)
	// the ConfigMap as an earlier publication left it, labelled by another actor since
	existing := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: configName, Namespace: workload.Namespace, Labels: map[string]string{"kept": "label"}},
	}
	if err := controllerutil.SetControllerReference(owner, existing, scheme); err != nil {
		t.Fatalf("own the configmap: %v", err)
	}
	cl := proxyTestClientBuilder(scheme).WithObjects(owner, existing).Build()
	publishWorkload(t, &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}, workload)

	key := types.NamespacedName{Namespace: workload.Namespace, Name: workload.Name}
	deploy := &appsv1.Deployment{}
	if err := cl.Get(ctx, key, deploy); err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	svc := &corev1.Service{}
	if err := cl.Get(ctx, key, svc); err != nil {
		t.Fatalf("get service: %v", err)
	}

	// the managed-by label scopes the child caches, so an extra label cannot displace it
	want := map[string]string{"gateway.networking.k8s.io/gateway-name": "edge", managedByLabel: managedByValue}
	for _, obj := range []client.Object{deploy, svc} {
		if !reflect.DeepEqual(obj.GetLabels(), want) {
			t.Errorf("%T labels = %v, want %v", obj, obj.GetLabels(), want)
		}
	}
	want["kept"] = "label"
	if got := fetchConfigMap(t, cl, configName).Labels; !reflect.DeepEqual(got, want) {
		t.Errorf("configmap labels = %v, want %v", got, want)
	}
	for what, got := range map[string]map[string]string{
		"deployment selector": deploy.Spec.Selector.MatchLabels,
		"pod labels":          deploy.Spec.Template.Labels,
		"service selector":    svc.Spec.Selector,
	} {
		if !reflect.DeepEqual(got, workload.Labels) {
			t.Errorf("%s = %v, want %v", what, got, workload.Labels)
		}
	}
}

// TestWorkload_ExtraLabelFindings reports the extra labels the API server would refuse, and nothing without any.
func TestWorkload_ExtraLabelFindings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		labels   map[string]string
		reported []string // the keys reported, in order
	}{
		{name: "none"},
		{name: "valid", labels: map[string]string{"gateway.networking.k8s.io/gateway-name": "edge", "tier": ""}},
		{name: "value too long", labels: map[string]string{"gateway.networking.k8s.io/gateway-name": strings.Repeat("g", 64)},
			reported: []string{"gateway.networking.k8s.io/gateway-name"}},
		{name: "invalid keys and values", labels: map[string]string{"bad key": "v", "fine": "ok", "ok": "bad value", "": "v"},
			reported: []string{"", "bad key", "ok"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workload, _ := nonProxyWorkload()
			workload.ExtraLabels = tc.labels
			got := workload.Validate()
			if len(got) != len(tc.reported) {
				t.Fatalf("Validate() = %q, want findings for %q", got, tc.reported)
			}
			for i, key := range tc.reported {
				if prefix := fmt.Sprintf("extra label %q: ", key); !strings.HasPrefix(got[i], prefix) {
					t.Errorf("finding %d = %q, want it to start %q", i, got[i], prefix)
				}
			}
		})
	}
}

// TestWorkload_CertificateSecretRollsThroughItsVolume moves a listener's certificate to another Secret on a workload that rolls
// only for startup settings: the startup revision stays, as the rendered certificate paths do, and the pod template's Secret
// volume names the new Secret, which rolls the pods.
func TestWorkload_CertificateSecretRollsThroughItsVolume(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	publish := func(secret string) (string, corev1.PodTemplateSpec) {
		t.Helper()
		workload, _ := nonProxyWorkload()
		workload.RollOnlyForStartupSettings = true
		workload.Spec.Listeners[0].TLS = &praxisv1alpha1.ListenerTLS{CertificateRef: praxisv1alpha1.LocalReference{Name: secret}}
		rendered, err := renderProxyConfig(ctx, newRenderReader(t), workload, corev1.IPv4Protocol)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		revision, err := (&WorkloadPublisher{}).startupRevision(workload, &RenderedWorkload{config: rendered, primary: corev1.IPv4Protocol})
		if err != nil {
			t.Fatalf("startup revision: %v", err)
		}
		return revision, buildPodTemplate(workload, revision, "edge-config", nil, "", corev1.IPv4Protocol, nil)
	}
	revision, template := publish("edge-tls")
	movedRevision, moved := publish("other-tls")
	if movedRevision != revision {
		t.Errorf("startup revision = %s, want %s: the rendered certificate paths are the same", movedRevision, revision)
	}
	if reflect.DeepEqual(moved, template) {
		t.Error("pod template unchanged, want its Secret volume to name the new Secret")
	}
}

// TestWorkload_StartupRevisionBoundary changes the startup revision of a workload that rolls only for startup settings for what
// Praxis v0.8.0 applies only when it starts, and for nothing a reload applies: server/reload.rs and
// server/reload_diagnostics.rs draw the line, and the pinned binary agrees. A workload that does not, as a Proxy does not, changes
// it for what computeStartupRevision hashes.
func TestWorkload_StartupRevisionBoundary(t *testing.T) {
	t.Parallel()

	base := func(startupOnly bool) *Workload {
		workload, _ := nonProxyWorkload()
		workload.RollOnlyForStartupSettings = startupOnly
		workload.Spec.FilterChains = append(workload.Spec.FilterChains,
			praxisv1alpha1.ProxyFilterChain{Name: "extra", Filters: []praxisv1alpha1.FilterEntry{{
				Name: "id", InlineFilter: &praxisv1alpha1.InlineFilter{Type: "request_id"},
			}}},
			praxisv1alpha1.ProxyFilterChain{Name: "gzip", Filters: []praxisv1alpha1.FilterEntry{{
				Name: "gz", InlineFilter: &praxisv1alpha1.InlineFilter{Type: compressionFilterType},
			}}},
		)
		return workload
	}
	revision := func(t *testing.T, workload *Workload, primary corev1.IPFamily) string {
		t.Helper()
		rendered, err := renderProxyConfig(t.Context(), newRenderReader(t), workload, primary)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		got, err := (&WorkloadPublisher{}).startupRevision(workload, &RenderedWorkload{config: rendered})
		if err != nil {
			t.Fatalf("startup revision: %v", err)
		}
		return got
	}
	loopback := "127.0.0.1"

	for _, tc := range []struct {
		name    string
		start   func(*Workload) // on both sides, before the change
		change  func(*Workload)
		primary corev1.IPFamily
		restart bool // rolling only for startup settings
		proxy   bool // rolling as a Proxy does
	}{
		{name: "nothing", change: func(*Workload) {}},
		{name: "a listener's chains replaced", proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].FilterChains = []string{"extra"}
		}},
		{name: "a chain added to a listener", proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].FilterChains = []string{"extra", "main"}
		}},
		{name: "a new chain for a listener", proxy: true, change: func(workload *Workload) {
			workload.Spec.FilterChains = append(workload.Spec.FilterChains, praxisv1alpha1.ProxyFilterChain{
				Name: "fresh", Filters: []praxisv1alpha1.FilterEntry{{Name: "id", InlineFilter: &praxisv1alpha1.InlineFilter{Type: "request_id"}}},
			})
			workload.Spec.Listeners[0].FilterChains = []string{"fresh"}
		}},
		{name: "a filter's config", change: func(workload *Workload) {
			workload.Spec.FilterChains[0].Filters[0].InlineFilter.Config = &runtime.RawExtension{Raw: []byte(`{"requests_per_second":25}`)}
		}},
		{name: "insecure options, which each new pipeline takes", proxy: true, change: func(workload *Workload) {
			workload.Spec.InsecureOptions = &praxisv1alpha1.InsecureOptions{
				AllowPrivateEndpoints: new(true), AllowPrivateUpstreams: new(true), AllowUnboundedBody: new(true), AllowPublicAdmin: new(true),
			}
		}},
		{name: "the replica count, service and labels", change: func(workload *Workload) {
			workload.Spec.Replicas = new(int32(3))
			workload.ServicePorts = map[string]int32{"http": 80}
			workload.ExtraLabels = map[string]string{"example.com/extra": "yes"}
		}},
		{name: "compression added to a listener", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].FilterChains = []string{"main", "gzip"}
		}},
		{name: "a listener's filter turned into compression", restart: true, change: func(workload *Workload) {
			workload.Spec.FilterChains[0].Filters[0].InlineFilter.Type = compressionFilterType
		}},
		{name: "the admin interface", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Admin = &praxisv1alpha1.Admin{Address: "127.0.0.1:9901"}
		}},
		{name: "the metrics endpoint", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Admin = &praxisv1alpha1.Admin{MetricsAddress: "0.0.0.0:19902"}
		}},
		// reload_diagnostics.rs asks for a restart on runtime.logging, and core/src/logging.rs builds the log subscriber, trace
		// export included, once for the process; a reload applies module log levels and filter timing
		{name: "the log stream", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Runtime = &praxisv1alpha1.ProxyRuntime{Logging: &praxisv1alpha1.RuntimeLogging{Output: new("stderr")}}
		}},
		{name: "how log writes are buffered", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Runtime = &praxisv1alpha1.ProxyRuntime{Logging: &praxisv1alpha1.RuntimeLogging{NonBlocking: new(false)}}
		}},
		{name: "trace export", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Telemetry = &praxisv1alpha1.Telemetry{OTLPEndpoint: "http://collector.observability:4317"}
		}},
		{name: "a module's log level and filter timing", change: func(workload *Workload) {
			workload.Spec.Runtime = &praxisv1alpha1.ProxyRuntime{
				LogOverrides: []praxisv1alpha1.LogOverride{{Module: "praxis_filter", Level: "debug"}},
			}
			workload.Spec.Metrics = &praxisv1alpha1.ProxyMetrics{FilterDuration: new(true)}
		}},
		{name: "a listener added", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners = append(workload.Spec.Listeners, praxisv1alpha1.Listener{Name: "alt", Port: 8081, FilterChains: []string{"main"}})
		}},
		{name: "a listener renamed", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].Name = "web"
		}},
		{name: "a listener's port", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].Port = 9090
		}},
		{name: "a listener's bind, which also adds the readiness listener", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].BindAddress = &loopback
		}},
		{name: "TLS on a listener", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].TLS = &praxisv1alpha1.ListenerTLS{CertificateRef: praxisv1alpha1.LocalReference{Name: "edge-tls"}}
		}},
		// the pod template's Secret volume rolls the pods either way
		{name: "a listener's certificate from another Secret", proxy: true,
			start: func(workload *Workload) {
				workload.Spec.Listeners[0].TLS = &praxisv1alpha1.ListenerTLS{CertificateRef: praxisv1alpha1.LocalReference{Name: "edge-tls"}}
			},
			change: func(workload *Workload) { workload.Spec.Listeners[0].TLS.CertificateRef.Name = "other-tls" }},
		{name: "the image", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.Image = "ghcr.io/praxis-proxy/praxis:next"
		}},
		{name: "the environment", restart: true, proxy: true, change: func(workload *Workload) {
			workload.Spec.SecretEnv = []praxisv1alpha1.SecretEnv{{Name: "KEY", SecretRef: praxisv1alpha1.SecretKeyRef{Name: "creds", Key: "key"}}}
		}},
		{name: "the family the readiness listener binds", primary: corev1.IPv6Protocol, restart: true, change: func(workload *Workload) {
			workload.Spec.Listeners[0].BindAddress = &loopback
		}},
	} {
		for _, startupOnly := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, startup settings only %t", tc.name, startupOnly), func(t *testing.T) {
				t.Parallel()
				want := tc.proxy
				if startupOnly {
					want = tc.restart
				}
				before, to := base(startupOnly), base(startupOnly)
				if tc.start != nil {
					tc.start(before)
					tc.start(to)
				}
				from := revision(t, before, corev1.IPv4Protocol)
				tc.change(to)
				if tc.primary != "" {
					// against the same spec on the cluster's own family, so only the readiness listener's address differs
					from = revision(t, to, corev1.IPv4Protocol)
					if restarts := revision(t, to, tc.primary) != from; restarts != want {
						t.Errorf("startup revision changed = %t, want %t", restarts, want)
					}
					return
				}
				if restarts := revision(t, to, corev1.IPv4Protocol) != from; restarts != want {
					t.Errorf("startup revision changed = %t, want %t", restarts, want)
				}
			})
		}
	}

	// removing compression reloads, but a stateless revision cannot tell the listener started with it, so it restarts too
	withCompression := base(true)
	withCompression.Spec.Listeners[0].FilterChains = []string{"main", "gzip"}
	if revision(t, withCompression, corev1.IPv4Protocol) == revision(t, base(true), corev1.IPv4Protocol) {
		t.Error("startup revision unchanged with compression removed, want the conservative restart")
	}

	// praxis pairs listeners by name, so their order is no startup setting; computeStartupRevision hashes them in order
	for _, startupOnly := range []bool{true, false} {
		alt := praxisv1alpha1.Listener{Name: "alt", Port: 8081, FilterChains: []string{"main"}}
		altLast, altFirst := base(startupOnly), base(startupOnly)
		altLast.Spec.Listeners = append(altLast.Spec.Listeners, alt)
		altFirst.Spec.Listeners = append([]praxisv1alpha1.Listener{alt}, altFirst.Spec.Listeners...)
		if reordered := revision(t, altLast, corev1.IPv4Protocol) != revision(t, altFirst, corev1.IPv4Protocol); reordered == startupOnly {
			t.Errorf("startup settings only %t: startup revision changed with the listener order = %t, want %t",
				startupOnly, reordered, !startupOnly)
		}
	}
}

// TestWorkload_RolloutTriggers publishes a change to a workload that rolls only for startup settings, as a Gateway's does, and
// pins whether the pod template changes with it; TestWorkload_StartupRevisionBoundary holds the rest of the matrix.
func TestWorkload_RolloutTriggers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*Workload)
		rolls  bool
	}{
		{name: "compression added to a chain a listener runs", rolls: true, change: func(workload *Workload) {
			workload.Spec.FilterChains[0].Filters = append(workload.Spec.FilterChains[0].Filters,
				praxisv1alpha1.FilterEntry{Name: "gz", InlineFilter: &praxisv1alpha1.InlineFilter{Type: compressionFilterType}})
		}},
		{name: "the chains a listener runs", change: func(workload *Workload) {
			workload.Spec.FilterChains = append(workload.Spec.FilterChains, praxisv1alpha1.ProxyFilterChain{
				Name: "extra", Filters: []praxisv1alpha1.FilterEntry{{Name: "id", InlineFilter: &praxisv1alpha1.InlineFilter{Type: "request_id"}}},
			})
			workload.Spec.Listeners[0].FilterChains = []string{"extra", "main"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			scheme := proxyTestScheme(t)
			workload, owner := nonProxyWorkload()
			workload.RollOnlyForStartupSettings = true
			cl := proxyTestClientBuilder(scheme).WithObjects(owner).Build()
			publisher := &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}
			published := func() (corev1.PodTemplateSpec, string) {
				t.Helper()
				rendered := publishWorkload(t, publisher, workload)
				deploy := &appsv1.Deployment{}
				if err := cl.Get(ctx, types.NamespacedName{Namespace: workload.Namespace, Name: workload.Name}, deploy); err != nil {
					t.Fatalf("get deployment: %v", err)
				}
				return deploy.Spec.Template, fetchConfigMap(t, cl, publishedConfigName(t, workload, rendered)).Data[configFileName]
			}

			before, beforeConfig := published()
			tc.change(workload)
			after, afterConfig := published()
			if rolled := !reflect.DeepEqual(before, after); rolled != tc.rolls {
				t.Errorf("pod template changed = %t, want %t", rolled, tc.rolls)
			}
			if afterConfig == beforeConfig {
				t.Error("the published config did not change")
			}
		})
	}
}

// TestWorkload_KeepRolloutRestart keeps the stamp kubectl rollout restart puts on the pod template on a workload that asks, so
// the restart rolls the pods while the rest of the template stays the publisher's; on one that does not, as on a Proxy, the next
// publish rewrites the template without it.
func TestWorkload_KeepRolloutRestart(t *testing.T) {
	t.Parallel()

	for _, keep := range []bool{true, false} {
		t.Run(fmt.Sprintf("kept %t", keep), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			scheme := proxyTestScheme(t)
			workload, owner := nonProxyWorkload()
			workload.KeepRolloutRestart = keep
			var deploymentUpdates atomic.Int32
			cl := proxyTestClientBuilder(scheme).WithObjects(owner).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if _, ok := obj.(*appsv1.Deployment); ok {
						deploymentUpdates.Add(1)
					}
					return c.Update(ctx, obj, opts...)
				},
			}).Build()
			publisher := &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}
			key := types.NamespacedName{Namespace: workload.Namespace, Name: workload.Name}
			publish := func() *appsv1.Deployment {
				t.Helper()
				publishWorkload(t, publisher, workload)
				deploy := &appsv1.Deployment{}
				if err := cl.Get(ctx, key, deploy); err != nil {
					t.Fatalf("get deployment: %v", err)
				}
				return deploy
			}
			edit := func(deploy *appsv1.Deployment, change func(*corev1.PodTemplateSpec)) {
				t.Helper()
				change(&deploy.Spec.Template)
				if err := cl.Update(ctx, deploy); err != nil {
					t.Fatalf("update deployment: %v", err)
				}
				deploymentUpdates.Store(0)
			}

			published := publish()
			publishedTemplate := published.Spec.Template.DeepCopy()
			want := published.Spec.Template.DeepCopy()
			want.Annotations[restartedAtAnnotation] = "2026-12-04T12:00:00Z"

			// what kubectl rollout restart writes
			edit(published, func(template *corev1.PodTemplateSpec) {
				template.Annotations[restartedAtAnnotation] = "2026-12-04T12:00:00Z"
			})
			if !keep {
				if after := publish(); !reflect.DeepEqual(after.Spec.Template, *publishedTemplate) || deploymentUpdates.Load() != 1 {
					t.Errorf("after a restart, %d Deployment updates left template %+v, want the published one without the stamp",
						deploymentUpdates.Load(), after.Spec.Template)
				}
				return
			}
			if after := publish(); !reflect.DeepEqual(after.Spec.Template, *want) || deploymentUpdates.Load() != 0 {
				t.Errorf("after a restart, %d Deployment updates left template %+v, want %+v untouched",
					deploymentUpdates.Load(), after.Spec.Template, *want)
			}

			// the rest of the template is still the publisher's: an image set by hand goes, the stamp stays
			edit(publish(), func(template *corev1.PodTemplateSpec) {
				template.Spec.Containers[0].Image = "example.com/other:latest"
			})
			if after := publish(); !reflect.DeepEqual(after.Spec.Template, *want) {
				t.Errorf("template = %+v, want the published one with the restart kept, %+v", after.Spec.Template, *want)
			}
		})
	}
}

// TestReconcileProxy_DropsARolloutRestart rewrites a Proxy's pod template without the stamp kubectl rollout restart puts on it,
// as a Proxy's workload does not keep a rollout restart.
func TestReconcileProxy_DropsARolloutRestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	proxy := guardTestProxy()
	cl := proxyTestClientBuilder(scheme).WithStatusSubresource(&praxisv1alpha1.Proxy{}).WithObjects(proxy).Build()
	r := &ProxyReconciler{Client: cl, APIReader: cl, Scheme: scheme}
	key := client.ObjectKeyFromObject(proxy)
	reconcile := func() *appsv1.Deployment {
		t.Helper()
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatalf("reconcile proxy: %v", err)
		}
		deploy := &appsv1.Deployment{}
		if err := cl.Get(ctx, key, deploy); err != nil {
			t.Fatalf("get deployment: %v", err)
		}
		return deploy
	}

	published := reconcile()
	want := published.Spec.Template.DeepCopy()
	// what kubectl rollout restart writes
	published.Spec.Template.Annotations[restartedAtAnnotation] = "2026-12-04T12:00:00Z"
	if err := cl.Update(ctx, published); err != nil {
		t.Fatalf("update deployment: %v", err)
	}
	if after := reconcile(); !reflect.DeepEqual(after.Spec.Template, *want) {
		t.Errorf("after a restart, template = %+v, want the published one without the stamp, %+v", after.Spec.Template, *want)
	}
}

// TestWorkload_DrainOnStop gives a stopping pod a preStop sleep, and a grace period that keeps Praxis's own after it, only when
// the workload asks, as no Proxy does.
func TestWorkload_DrainOnStop(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scheme := proxyTestScheme(t)
	workload, owner := nonProxyWorkload()
	template := buildPodTemplate(workload, "revision", "edge-config", nil, "", "", nil)
	if lifecycle := template.Spec.Containers[0].Lifecycle; lifecycle != nil {
		t.Errorf("lifecycle without DrainOnStop = %+v, want none", lifecycle)
	}
	if grace := *template.Spec.TerminationGracePeriodSeconds; grace != defaultTerminationGracePeriod {
		t.Errorf("grace period without DrainOnStop = %d, want %d", grace, defaultTerminationGracePeriod)
	}

	workload.DrainOnStop = true
	cl := proxyTestClientBuilder(scheme).WithObjects(owner).Build()
	publishWorkload(t, &WorkloadPublisher{Client: cl, APIReader: cl, Scheme: scheme}, workload)
	deploy := &appsv1.Deployment{}
	if err := cl.Get(ctx, types.NamespacedName{Namespace: workload.Namespace, Name: workload.Name}, deploy); err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	want := &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: preStopWaitSeconds}}}
	if lifecycle := deploy.Spec.Template.Spec.Containers[0].Lifecycle; !reflect.DeepEqual(lifecycle, want) {
		t.Errorf("lifecycle = %+v, want a preStop sleep of %d s", lifecycle, preStopWaitSeconds)
	}
	// praxis keeps the 30 s it has today after SIGTERM, for its 5 s drain and its runtimes' shutdown
	if grace := *deploy.Spec.Template.Spec.TerminationGracePeriodSeconds; grace != preStopWaitSeconds+defaultTerminationGracePeriod {
		t.Errorf("grace period = %d, want the sleep and %d s after it", grace, defaultTerminationGracePeriod)
	}
}
