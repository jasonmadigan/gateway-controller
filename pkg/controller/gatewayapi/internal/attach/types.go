// Package attach decides what a Gateway serves: which listeners are valid.
// It reads only what it is given and writes nothing.
package attach

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// Input is one Gateway and everything its attachment reads.
type Input struct {
	Gateway *gatewayv1.Gateway
}

// Output is what to serve and what to report.
type Output struct {
	// Gateway has no ports when no listener serves.
	Gateway *ir.Gateway
	// Conditions holds the Gateway's Accepted condition. Programmed is the
	// caller's, since it depends on publishing.
	Conditions []metav1.Condition
	// Listeners has one status per spec listener, in spec order, without a
	// Programmed condition.
	Listeners []gatewayv1.ListenerStatus
}
