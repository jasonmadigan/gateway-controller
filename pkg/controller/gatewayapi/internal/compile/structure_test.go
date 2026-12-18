package compile

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/praxis"
)

// what a spec must meet before praxis v0.8.0 (git c3d2ae3) loads the shared
// renderer's output, as far as it can be checked without the binary: the
// proxy api's patterns, what validateProxySpec refuses, and the load errors
// of its source under crates/: core/src/config/validate.rs and, in the
// validate directory beside it, rules.rs, filter_chain.rs and
// listener/rules.rs;
// filter/src/pipeline/checks.rs and build.rs; and tls/src/config/listener.rs

var (
	// the Proxy API's listener and chain name patterns
	listenerNamePattern = regexp.MustCompile(`^([a-z0-9]+-)*[a-z0-9]*[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	chainNamePattern    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// praxis's pattern for listener and chain names
	praxisNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	// keys of a rendered filter the renderer owns, which an inline config may not set
	reservedConfigKeys = []string{"conditions", "config_path", "failure_mode", "filter", "name", "response_conditions"}
)

const (
	maxListenerName = 15
	maxChainName    = 63
	maxChains       = 1000
)

// structureProblems returns every rule the output breaks
func structureProblems(out *Output) []string {
	check := &structureCheck{}
	if out.Spec == nil {
		if len(out.Listeners) > 0 {
			check.fail("listeners without a spec")
		}
		return check.problems
	}
	check.spec(out)
	for at := range out.Spec.Listeners {
		listener := &out.Spec.Listeners[at]
		filters, err := decodePipeline(out.Spec, listener)
		if err != nil {
			check.fail("listener %q: %v", listener.Name, err)
			continue
		}
		check.pipeline(listener.Name, filters)
	}
	check.reservedKeys(out.Spec)
	for _, finding := range asWorkload(out).Validate() {
		check.fail("workload: %s", finding)
	}
	return check.problems
}

type structureCheck struct {
	problems []string
}

func (c *structureCheck) fail(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// spec checks names, references and ports
func (c *structureCheck) spec(out *Output) {
	spec := out.Spec
	if len(spec.Listeners) == 0 || len(spec.Listeners) != len(out.Listeners) {
		c.fail("%d listeners in the spec, %d in the extras", len(spec.Listeners), len(out.Listeners))
	}
	if len(spec.FilterChains) > maxChains {
		c.fail("%d chains", len(spec.FilterChains))
	}
	chains := map[string]*praxisv1alpha1.ProxyFilterChain{}
	for at := range spec.FilterChains {
		chain := &spec.FilterChains[at]
		if !chainNamePattern.MatchString(chain.Name) || !praxisNamePattern.MatchString(chain.Name) || len(chain.Name) > maxChainName {
			c.fail("chain name %q", chain.Name)
		}
		if chains[chain.Name] != nil {
			c.fail("chain %q is defined twice", chain.Name)
		}
		chains[chain.Name] = chain
		if len(chain.Filters) == 0 {
			c.fail("chain %q has %d filters", chain.Name, len(chain.Filters))
		}
	}
	names, containerPorts, servicePorts := map[string]bool{}, map[int32]bool{}, map[int32]bool{}
	used := map[string]bool{}
	for _, listener := range spec.Listeners {
		if !listenerNamePattern.MatchString(listener.Name) || !praxisNamePattern.MatchString(listener.Name) ||
			len(listener.Name) > maxListenerName || names[listener.Name] {
			c.fail("listener name %q", listener.Name)
		}
		names[listener.Name] = true
		extras, found := out.Listeners[listener.Name]
		if !found || servicePorts[extras.ServicePort] || listener.Name != "port-"+strconv.Itoa(int(extras.ServicePort)) {
			c.fail("listener %q has service port %d", listener.Name, extras.ServicePort)
		}
		servicePorts[extras.ServicePort] = true
		if listener.Port < firstUnprivilegedPort || listener.Port > maxPort || containerPorts[listener.Port] {
			c.fail("listener %q has container port %d", listener.Name, listener.Port)
		}
		if extras.ServicePort >= firstUnprivilegedPort && listener.Port != extras.ServicePort {
			c.fail("listener %q moves port %d to %d", listener.Name, extras.ServicePort, listener.Port)
		}
		containerPorts[listener.Port] = true
		c.references(&listener, chains, used)
	}
	for name := range chains {
		if !used[name] {
			c.fail("chain %q is not referenced", name)
		}
	}
}

// references checks the chains a listener runs, which validateProxySpec
// wants defined and free of filters that share a name
func (c *structureCheck) references(listener *praxisv1alpha1.Listener, chains map[string]*praxisv1alpha1.ProxyFilterChain, used map[string]bool) {
	if len(listener.FilterChains) == 0 {
		c.fail("listener %q has no chain", listener.Name)
	}
	entries := map[string]bool{}
	for _, name := range listener.FilterChains {
		chain := chains[name]
		if chain == nil || used[name] {
			c.fail("listener %q references chain %q, which is undefined or already used", listener.Name, name)
			continue
		}
		used[name] = true
		for _, entry := range chain.Filters {
			if entry.Name == "" || entries[entry.Name] {
				c.fail("listener %q runs two filters named %q", listener.Name, entry.Name)
			}
			entries[entry.Name] = true
		}
	}
}

// pipeline checks one listener's filters in the order they run
func (c *structureCheck) pipeline(listener string, filters []modelFilter) {
	for at := range filters {
		filter := &filters[at]
		switch filter.kind {
		case "static_response":
			// an unconditional one answers everything, so nothing may follow it
			if at != len(filters)-1 {
				c.fail("%s: unconditional static response %q is not alone", listener, filter.name)
			}
		}
	}
}

// reservedKeys checks no inline config sets a key the renderer owns
func (c *structureCheck) reservedKeys(spec *praxisv1alpha1.ProxySpec) {
	for _, chain := range spec.FilterChains {
		for _, entry := range chain.Filters {
			var settings map[string]any
			if err := json.Unmarshal(entry.InlineFilter.Config.Raw, &settings); err != nil {
				c.fail("filter %q: %v", entry.Name, err)
				continue
			}
			for _, key := range reservedConfigKeys {
				if _, set := settings[key]; set {
					c.fail("filter %q sets the reserved key %q", entry.Name, key)
				}
			}
		}
	}
}

// asWorkload wraps an output the way a caller publishes it, rolling only for
// startup settings as a gateway does
func asWorkload(out *Output) *praxis.Workload {
	workload := &praxis.Workload{
		Name: "gateway", Namespace: "gateway-ns", Spec: out.Spec.DeepCopy(),
		ServicePorts:               map[string]int32{},
		RollOnlyForStartupSettings: true,
	}
	for name, extras := range out.Listeners {
		workload.ServicePorts[name] = extras.ServicePort
	}
	return workload
}
