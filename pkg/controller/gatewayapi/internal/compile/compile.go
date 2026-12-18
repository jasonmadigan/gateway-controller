package compile

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/runtime"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

const (
	// a privileged port moves up by the offset, then a band at a time while taken
	firstUnprivilegedPort = 1024
	privilegedPortOffset  = 8000

	filterStaticResponse = "static_response"

	notFoundStatus = 404
)

// Compile turns what a Gateway serves into the configuration of its Praxis workload.
func Compile(gw *ir.Gateway, opts Options) (*Output, error) {
	if gw == nil {
		return nil, errors.New("gateway is nil")
	}
	containerPorts, err := mapPorts(gw.Ports)
	if err != nil {
		return nil, err
	}
	out := &Output{}
	spec := &praxisv1alpha1.ProxySpec{Image: opts.Image}
	for at := range gw.Ports {
		port := &gw.Ports[at]
		listener := praxisv1alpha1.Listener{Name: "port-" + strconv.Itoa(int(port.Number)), Port: containerPorts[port.Number]}
		compiled, err := compilePort(port, listener.Name)
		if err != nil {
			return nil, fmt.Errorf("port %d: %w", port.Number, err)
		}
		if len(compiled.chains) == 0 {
			continue
		}
		for _, chain := range compiled.chains {
			listener.FilterChains = append(listener.FilterChains, chain.Name)
		}
		spec.Listeners = append(spec.Listeners, listener)
		spec.FilterChains = append(spec.FilterChains, compiled.chains...)
		if out.Listeners == nil {
			out.Listeners = map[string]ListenerExtras{}
		}
		out.Listeners[listener.Name] = ListenerExtras{ServicePort: port.Number}
	}
	if len(spec.Listeners) > 0 {
		out.Spec = spec
	}
	return out, nil
}

// mapPorts keeps each privileged port in its own residue mod 1024, so two
// never collide and each one's place depends only on the unprivileged ports
func mapPorts(ports []ir.Port) (map[int32]int32, error) {
	taken := map[int32]bool{}
	for at, port := range ports {
		if port.Number < 1 || port.Number > maxPort {
			return nil, fmt.Errorf("port %d is out of range", port.Number)
		}
		if at > 0 && port.Number <= ports[at-1].Number {
			return nil, fmt.Errorf("port %d is out of order or repeated", port.Number)
		}
		taken[port.Number] = true
	}
	mapped := make(map[int32]int32, len(ports))
	for _, port := range ports {
		container := port.Number
		if container < firstUnprivilegedPort {
			container += privilegedPortOffset
			for taken[container] {
				container += firstUnprivilegedPort
			}
		}
		if container > maxPort {
			return nil, fmt.Errorf("port %d has no free container port", port.Number)
		}
		mapped[port.Number] = container
	}
	return mapped, nil
}

// compilePort returns no chains for a port it cannot serve
// compiledPort has no chains when the port cannot be served
type compiledPort struct {
	chains []praxisv1alpha1.ProxyFilterChain
}

func compilePort(port *ir.Port, name string) (*compiledPort, error) {
	if port.Protocol != ir.ProtocolHTTP {
		return nil, fmt.Errorf("unknown protocol %q", port.Protocol)
	}
	return compileListeners(port, name)
}

// compileListeners compiles the listeners of a port
func compileListeners(port *ir.Port, name string) (*compiledPort, error) {
	compiled := &compiledPort{}
	if port.Protocol == ir.ProtocolHTTP {
		var err error
		if compiled.chains, err = chains(name); err != nil {
			return nil, err
		}
	}
	return compiled, nil
}

type staticResponseConfig struct {
	Status int `json:"status"`
}

type filter struct {
	name, kind string
	config     any
}

func chains(prefix string) ([]praxisv1alpha1.ProxyFilterChain, error) {
	routing := filters()
	first, err := newChain(prefix+"-routing", routing)
	if err != nil {
		return nil, err
	}
	chains := []praxisv1alpha1.ProxyFilterChain{first}
	return chains, nil
}

// filters returns the routing filters
func filters() []filter {
	// praxis takes no empty router, and no route means no match
	return []filter{{name: "not-found", kind: filterStaticResponse, config: staticResponseConfig{Status: notFoundStatus}}}
}

func newChain(name string, filters []filter) (praxisv1alpha1.ProxyFilterChain, error) {
	chain := praxisv1alpha1.ProxyFilterChain{Name: name, Filters: make([]praxisv1alpha1.FilterEntry, 0, len(filters))}
	for _, from := range filters {
		raw, err := json.Marshal(from.config)
		if err != nil {
			return chain, fmt.Errorf("filter %q: %w", from.name, err)
		}
		entry := praxisv1alpha1.FilterEntry{
			Name:         from.name,
			InlineFilter: &praxisv1alpha1.InlineFilter{Type: from.kind, Config: &runtime.RawExtension{Raw: raw}},
		}
		chain.Filters = append(chain.Filters, entry)
	}
	return chain, nil
}
