package praxis

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
)

// Workload is the proxy runtime published for one owner.
type Workload struct {
	Owner     client.Object     // controller owner of every published object
	Name      string            // names the Deployment and Service, and prefixes the ConfigMap name
	Namespace string            // holds the published objects and resolves the spec's local references
	Labels    map[string]string // pod labels, which the Deployment and Service select on
	Spec      *praxisv1alpha1.ProxySpec
}

// Validate reports why the workload cannot be published; it is empty when it can.
func (w *Workload) Validate() []string {
	if w.Spec == nil {
		return []string{"spec: required"}
	}
	return validateProxySpec(w.Spec)
}

// rendersReadinessListener reports whether the config carries the readiness listener: when no spec listener answers the
// kubelet's probe on the pod IP.
func (w *Workload) rendersReadinessListener(primary corev1.IPFamily) bool {
	return podIPListener(w.Spec, primary) == nil
}

// podLabels returns a copy, so no two published objects share a map.
func (w *Workload) podLabels() map[string]string {
	return maps.Clone(w.Labels)
}

// WorkloadPublisher publishes a Workload: after Workload.Validate, call Render, ResolveReferences, ServiceFamilyConflict and Publish in that order.
type WorkloadPublisher struct {
	client.Client
	// APIReader reads the referenced Secrets, ConfigMaps and ServiceAccounts straight from the API server, as ProxyReconciler.APIReader does
	APIReader client.Reader
	Scheme    *runtime.Scheme

	// renderFrom is what Render reads the spec's references through; nil reads through the client. The Proxy controller
	// sets its snapshot of the Policies it looked up, so the config and the status it reports come of the same reads.
	renderFrom client.Reader
}

// RenderedWorkload is what Render produced, in the form Publish takes.
type RenderedWorkload struct {
	config  *renderedConfig
	primary corev1.IPFamily
}

// PublishResult is what Publish leaves for a later publish to finish.
type PublishResult struct {
	// PrunePending is set while a ConfigMap of a superseded mount layout is kept for pods that may still mount it; it goes once
	// the Deployment has rolled out, on a publish after that
	PrunePending bool
}

// publishError names the published object whose write failed.
type publishError struct {
	stage publicationStage
	err   error
}

func (e *publishError) Error() string { return e.err.Error() }

func (e *publishError) Unwrap() error { return e.err }

// Render renders the workload's Praxis configuration; renderErr reports a spec that does not render, err a failed read.
func (r *WorkloadPublisher) Render(ctx context.Context, workload *Workload) (rendered *RenderedWorkload, renderErr, err error) {
	// the pod network's primary family decides which wildcard the
	// readiness listener binds and which spec listeners the probe reaches
	primary, err := clusterPrimaryIPFamily(ctx, r.Client)
	if err != nil {
		return nil, nil, fmt.Errorf("read cluster primary IP family: %w", err)
	}
	reader := r.renderFrom
	if reader == nil {
		reader = r.Client
	}
	config, renderErr := renderProxyConfig(ctx, reader, workload, primary)
	if renderErr != nil {
		return nil, renderErr, nil
	}
	// Canonicalise the projection order once so reference resolution, the
	// mount-layout key, and the rendered volumes all see a stable ordering.
	// planProjections preserves declaration order, so without this a pure
	// reordering of file declarations — identical mount layout — would
	// reorder the pod template's volumes and roll the Deployment for nothing.
	sortProjections(config.Projections)
	return &RenderedWorkload{config: config, primary: primary}, nil, nil
}

// ResolveReferences reports the references of the rendered workload that do not resolve: the Secrets and file sources missing
// from the cluster or lacking a key, a ServiceAccount the spec names that does not exist, and those the render found it cannot
// serve. It is empty when all resolve.
func (r *WorkloadPublisher) ResolveReferences(ctx context.Context, workload *Workload, rendered *RenderedWorkload) []string {
	return append(r.resolveReferences(ctx, workload, rendered.config.Projections), rendered.config.UnresolvedRefs...)
}

// ServiceFamilyConflict reports a spec whose Service IP families the existing Service cannot take; err is a failed read.
func (r *WorkloadPublisher) ServiceFamilyConflict(ctx context.Context, workload *Workload) (conflict, err error) {
	var existing corev1.Service
	key := client.ObjectKey{Namespace: workload.Namespace, Name: workload.Name}
	if err := r.Get(ctx, key, &existing); err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get service: %w", err)
	}
	return retainedFamilyConflict(workload, &existing), nil
}

// Publish writes the config ConfigMap, the policy documents ConfigMap when there are documents, and the Deployment; removes the
// ConfigMaps of a superseded mount layout once the Deployment has rolled out; writes the Service. It stops at the first failure.
func (r *WorkloadPublisher) Publish(ctx context.Context, workload *Workload, rendered *RenderedWorkload) (PublishResult, error) {
	config := rendered.config
	startupRevision, err := r.startupRevision(workload, rendered)
	if err != nil {
		return PublishResult{}, err
	}

	// The config ConfigMap name is keyed on the pod's mount layout, not just
	// the config content: an edit that keeps the same mounts hot-reloads through
	// the existing ConfigMap, but one that changes which paths a pod must mount
	// can only take effect in a fresh pod, so it must publish under a new name
	// and roll the Deployment rather than mutate the ConfigMap pods have already
	// mounted. The layout covers file projections and the generated policy
	// document names: changing a config_path must publish a fresh pair so it
	// cannot race independent ConfigMap volume updates in running pods.
	layoutKey, err := publicationLayoutKey(config, workload.Spec)
	if err != nil {
		return PublishResult{}, err
	}
	cmName := configMapName(workload, layoutKey)

	if err := r.reconcileConfigMap(ctx, workload, config.Config, cmName); err != nil {
		return PublishResult{}, &publishError{stage: stageConfigMap, err: fmt.Errorf("reconcile configmap: %w", err)}
	}

	// Publish the policy documents the Deployment mounts before it is
	// reconciled, so the ConfigMap exists when the pod template references it.
	// The policy-documents ConfigMap is keyed on the same mount layout as the
	// config ConfigMap, so a changed document filename or file projection rolls
	// onto a fresh pair. When a workload references no policy
	// documents nothing is published: any prior <name>-policies-<hash>
	// revision is reclaimed after rollout by pruneOrphanConfigMaps, never
	// deleted eagerly here (an eager delete would also risk removing a
	// like-named user-owned ConfigMap the controller does not own).
	policyDocsCMName := ""
	if len(config.PolicyDocuments) > 0 {
		policiesName := policiesConfigMapName(workload, layoutKey)
		if err := r.reconcilePolicyDocuments(ctx, workload, policiesName, config.PolicyDocuments); err != nil {
			return PublishResult{}, &publishError{stage: stagePolicyDocuments, err: fmt.Errorf("reconcile policy documents: %w", err)}
		}
		policyDocsCMName = policiesName
	}

	if err := r.reconcileDeployment(ctx, workload, startupRevision, cmName, config.Projections, policyDocsCMName,
		rendered.primary, config.TokenProjections); err != nil {
		return PublishResult{}, &publishError{stage: stageDeployment, err: fmt.Errorf("reconcile deployment: %w", err)}
	}

	// A mount-layout change publishes a new ConfigMap name without
	// removing the one the previous generation of pods mounted; prune it
	// once it is safe to, i.e. once the Deployment rollout that moved
	// pods onto the new name has fully converged.
	pending, err := r.pruneOrphanConfigMaps(ctx, workload, cmName, policyDocsCMName)
	if err != nil {
		return PublishResult{}, fmt.Errorf("prune orphan configmaps: %w", err)
	}

	if err := r.reconcileService(ctx, workload); err != nil {
		return PublishResult{}, &publishError{stage: stageService, err: fmt.Errorf("reconcile service: %w", err)}
	}
	return PublishResult{PrunePending: pending}, nil
}

// startupRevision hashes the settings that need a Praxis restart: the spec's, as computeStartupRevision hashes them.
func (r *WorkloadPublisher) startupRevision(workload *Workload, rendered *RenderedWorkload) (string, error) {
	return startupRevisionWithTokens(workload.Spec, rendered.config.TokenProjections)
}
