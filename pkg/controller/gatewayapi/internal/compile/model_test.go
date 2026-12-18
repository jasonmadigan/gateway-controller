package compile

import (
	"fmt"
	"slices"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// ruleOutcome is where a request the rule serves must end
func ruleOutcome(rule *ir.Rule) outcome {
	if rule.Backend.Status != 0 {
		return outcome{status: rule.Backend.Status}
	}
	var endpoints []string
	for _, group := range rule.Backend.Groups {
		for _, member := range group.Endpoints {
			endpoints = append(endpoints, fmt.Sprintf("%s:%d", member.Address, member.Port))
		}
	}
	slices.Sort(endpoints)
	return outcome{endpoints: slices.Compact(endpoints)}
}
