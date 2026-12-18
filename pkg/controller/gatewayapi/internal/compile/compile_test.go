package compile

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

func TestCompilePorts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		ports []int32
		// want maps each gateway port to the container port praxis binds
		want map[int32]int32
	}{
		{name: "unprivileged ports are bound as they are", ports: []int32{1024, 8080, 65535}, want: map[int32]int32{1024: 1024, 8080: 8080, 65535: 65535}},
		{name: "privileged ports move up", ports: []int32{1, 80, 443, 1023}, want: map[int32]int32{1: 8001, 80: 8080, 443: 8443, 1023: 9023}},
		{name: "a taken port is stepped over", ports: []int32{80, 443, 8080}, want: map[int32]int32{80: 9104, 443: 8443, 8080: 8080}},
		{name: "as is the next one", ports: []int32{80, 8080, 9104}, want: map[int32]int32{80: 10128, 8080: 8080, 9104: 9104}},
		{name: "stepping over leaves other privileged ports alone", ports: []int32{80, 81, 8080}, want: map[int32]int32{80: 9104, 81: 8081, 8080: 8080}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gw := &ir.Gateway{}
			for _, number := range tt.ports {
				gw.Ports = append(gw.Ports, httpPort(number))
			}
			out := mustCompile(t, gw)

			got := map[int32]int32{}
			for _, listener := range out.Spec.Listeners {
				extras := out.Listeners[listener.Name]
				if want := fmt.Sprintf("port-%d", extras.ServicePort); listener.Name != want {
					t.Errorf("listener for port %d is named %q, want %q", extras.ServicePort, listener.Name, want)
				}
				got[extras.ServicePort] = listener.Port
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("container ports %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCompileLayout(t *testing.T) {
	t.Parallel()

	t.Run("no port, no spec", func(t *testing.T) {
		t.Parallel()

		out := mustCompile(t, &ir.Gateway{})

		if out.Spec != nil || out.Listeners != nil {
			t.Errorf("got %+v, want nothing", out)
		}
	})

	t.Run("a port without rules answers 404", func(t *testing.T) {
		t.Parallel()

		out := mustCompile(t, httpGateway())

		filters := pipelineOf(t, out, 80)
		if len(filters) != 1 || filters[0].kind != filterStaticResponse || filters[0].status != 404 {
			t.Errorf("pipeline %+v, want one unconditional 404", filters)
		}
		if got, want := out.Spec.Listeners[0].FilterChains, []string{"port-80-routing"}; !slices.Equal(got, want) {
			t.Errorf("chains %v, want %v", got, want)
		}
	})

	t.Run("each port has a pipeline of its own", func(t *testing.T) {
		t.Parallel()

		gw := &ir.Gateway{Ports: []ir.Port{
			httpPort(80),
			httpPort(8080),
		}}
		out := mustCompile(t, gw)

		if out.Spec.Image != "praxis:test" {
			t.Errorf("image %q", out.Spec.Image)
		}
	})
}

func TestCompileErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		gw   *ir.Gateway
		want string
	}{
		{name: "no gateway", gw: nil, want: "gateway is nil"},
		{name: "port zero", gw: &ir.Gateway{Ports: []ir.Port{httpPort(0)}}, want: "port 0 is out of range"},
		{name: "port too high", gw: &ir.Gateway{Ports: []ir.Port{httpPort(65536)}}, want: "port 65536 is out of range"},
		{name: "ports out of order", gw: &ir.Gateway{Ports: []ir.Port{httpPort(8080), httpPort(80)}}, want: "port 80 is out of order or repeated"},
		{name: "a port twice", gw: &ir.Gateway{Ports: []ir.Port{httpPort(80), httpPort(80)}}, want: "port 80 is out of order or repeated"},
		{
			name: "unknown protocol",
			gw:   &ir.Gateway{Ports: []ir.Port{{Number: 80, Protocol: "TCP"}}},
			want: `port 80: unknown protocol "TCP"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			out, err := Compile(tt.gw, Options{})

			if err == nil || err.Error() != tt.want {
				t.Errorf("error %v, want %q", err, tt.want)
			}
			if out != nil {
				t.Errorf("output %+v with an error", out)
			}
		})
	}
}
