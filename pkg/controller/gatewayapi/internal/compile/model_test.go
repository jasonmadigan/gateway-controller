package compile

import (
	"fmt"
	"math/rand/v2"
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

func randomSubset[T any](rng *rand.Rand, pool []T, size int) []T {
	picked := make([]T, 0, size)
	for _, at := range rng.Perm(len(pool))[:size] {
		picked = append(picked, pool[at])
	}
	return picked
}
