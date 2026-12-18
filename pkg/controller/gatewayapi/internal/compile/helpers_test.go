package compile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// httpGateway serves port 80 through one listener named "http"
func httpGateway() *ir.Gateway {
	return &ir.Gateway{Ports: []ir.Port{httpPort(80)}}
}

func httpPort(number int32) ir.Port {
	return ir.Port{Number: number, Protocol: ir.ProtocolHTTP, Listeners: []ir.Listener{{Name: "http"}}}
}

// mustCompile compiles and fails the test when
// the output breaks a structural rule
func mustCompile(t *testing.T, gw *ir.Gateway) *Output {
	t.Helper()
	out, err := Compile(gw, Options{Image: "praxis:test"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if problems := structureProblems(out); len(problems) > 0 {
		t.Fatalf("structure:\n%s", strings.Join(problems, "\n"))
	}
	return out
}

// pipelineOf decodes the pipeline of the listener for a gateway port
func pipelineOf(t *testing.T, out *Output, port int32) []modelFilter {
	t.Helper()
	filters, err := portPipeline(out, port)
	if err != nil {
		t.Fatal(err)
	}
	return filters
}

func portPipeline(out *Output, port int32) ([]modelFilter, error) {
	if out.Spec == nil {
		return nil, fmt.Errorf("no spec")
	}
	name := fmt.Sprintf("port-%d", port)
	at := slices.IndexFunc(out.Spec.Listeners, func(listener praxisv1alpha1.Listener) bool { return listener.Name == name })
	if at < 0 {
		return nil, fmt.Errorf("no listener %q", name)
	}
	return decodePipeline(out.Spec, &out.Spec.Listeners[at])
}
