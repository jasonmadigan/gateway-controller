package attach

import (
	"testing"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// sameNamespaceRules is the intermediate form of the same-namespace Gateway
// serving rules.
func sameNamespaceRules(rules ...ir.Rule) *ir.Gateway {
	return &ir.Gateway{Ports: []ir.Port{port(80, ir.ProtocolHTTP, servedListener("http", "", rules...))}}
}

func headerIs(name, value string) ir.HeaderMatch {
	return ir.HeaderMatch{Name: name, Value: value}
}

func requestHeaderModifier(modifier gatewayv1.HTTPHeaderFilter) gatewayv1.HTTPRouteFilter {
	return gatewayv1.HTTPRouteFilter{
		Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier, RequestHeaderModifier: &modifier,
	}
}

func setHeaders(pairs ...string) []gatewayv1.HTTPHeader {
	var headers []gatewayv1.HTTPHeader
	for idx := 0; idx+1 < len(pairs); idx += 2 {
		headers = append(headers, gatewayv1.HTTPHeader{Name: gatewayv1.HTTPHeaderName(pairs[idx]), Value: pairs[idx+1]})
	}
	return headers
}

func TestMatchingConformance(t *testing.T) {
	v1, v2, v3 := forwardTo(group(1, infraV1...)), forwardTo(group(1, infraV2...)), forwardTo(group(1, infraV3...))

	run(t, []scenario{
		{
			name: "HTTPRouteExactPathMatching",
			cluster: conformanceBase().add(route(infraNS, "exact-matching", parent("same-namespace"),
				rule(match(exact("/one")), backend("infra-backend-v1", 8080)),
				rule(match(exact("/two")), backend("infra-backend-v2", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "exact-matching")},
			served: func(c *cluster) *ir.Gateway {
				return sameNamespaceRules(
					servedRule(c.source(infraNS, "exact-matching", 0), anyHost, []ir.Match{matchExact("/one")}, v1),
					servedRule(c.source(infraNS, "exact-matching", 1), anyHost, []ir.Match{matchExact("/two")}, v2))
			},
		},
		{
			name: "HTTPRouteHeaderMatching",
			cluster: conformanceBase().add(route(infraNS, "header-matching", parent("same-namespace"),
				rule(match(header("version", "one")), backend("infra-backend-v1", 8080)),
				rule(match(header("version", "two")), backend("infra-backend-v2", 8080)),
				rule(match(header("version", "two"), header("color", "orange")), backend("infra-backend-v1", 8080)),
				rule(match(header("color", "blue")), match(header("color", "green")), backend("infra-backend-v1", 8080)),
				rule(match(header("color", "red")), match(header("color", "yellow")), backend("infra-backend-v2", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "header-matching")},
			served: func(c *cluster) *ir.Gateway {
				source := func(idx int) ir.RuleSource { return c.source(infraNS, "header-matching", idx) }
				return sameNamespaceRules(
					servedRule(source(0), anyHost, []ir.Match{matchPrefix("/", headerIs("version", "one"))}, v1),
					servedRule(source(1), anyHost, []ir.Match{matchPrefix("/", headerIs("version", "two"))}, v2),
					servedRule(source(2), anyHost, []ir.Match{
						matchPrefix("/", headerIs("version", "two"), headerIs("color", "orange")),
					}, v1),
					servedRule(source(3), anyHost, []ir.Match{
						matchPrefix("/", headerIs("color", "blue")), matchPrefix("/", headerIs("color", "green")),
					}, v1),
					servedRule(source(4), anyHost, []ir.Match{
						matchPrefix("/", headerIs("color", "red")), matchPrefix("/", headerIs("color", "yellow")),
					}, v2))
			},
		},
		{
			name: "HTTPRouteMatching",
			cluster: conformanceBase().add(route(infraNS, "matching", parent("same-namespace"),
				rule(match(prefix("/")), match(header("version", "one")), backend("infra-backend-v1", 8080)),
				rule(match(prefix("/v2")), match(header("version", "two")), backend("infra-backend-v2", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "matching")},
			served: func(c *cluster) *ir.Gateway {
				return sameNamespaceRules(
					servedRule(c.source(infraNS, "matching", 0), anyHost, []ir.Match{
						matchPrefix("/"), matchPrefix("/", headerIs("version", "one")),
					}, v1),
					servedRule(c.source(infraNS, "matching", 1), anyHost, []ir.Match{
						matchPrefix("/v2"), matchPrefix("/", headerIs("version", "two")),
					}, v2))
			},
		},
		{
			name: "HTTPRouteMatchingAcrossRoutes",
			cluster: conformanceBase().add(
				route(infraNS, "matching-part1", parent("same-namespace"),
					gatewayv1.Hostname("example.com"), gatewayv1.Hostname("example.net"),
					rule(match(prefix("/")), match(header("version", "one")), backend("infra-backend-v1", 8080))),
				route(infraNS, "matching-part2", gatewayv1.Hostname("example.com"), parent("same-namespace"),
					rule(match(prefix("/v2")), match(header("version", "two")), backend("infra-backend-v2", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 2)},
			routes:    []routeWant{accepted(infraNS, "matching-part1"), accepted(infraNS, "matching-part2")},
			served: func(c *cluster) *ir.Gateway {
				return sameNamespaceRules(
					servedRule(c.source(infraNS, "matching-part1", 0), []string{"example.com", "example.net"}, []ir.Match{
						matchPrefix("/"), matchPrefix("/", headerIs("version", "one")),
					}, v1),
					servedRule(c.source(infraNS, "matching-part2", 0), []string{"example.com"}, []ir.Match{
						matchPrefix("/v2"), matchPrefix("/", headerIs("version", "two")),
					}, v2))
			},
		},
		{
			name: "HTTPRoutePathMatchOrder",
			cluster: conformanceBase().add(route(infraNS, "path-matching-order", parent("same-namespace"),
				rule(match(exact("/match")), backend("infra-backend-v1", 8080)),
				rule(match(exact("/match/exact")), backend("infra-backend-v2", 8080)),
				rule(match(exact("/match/exact/one")), backend("infra-backend-v3", 8080)),
				rule(match(prefix("/match/")), backend("infra-backend-v3", 8080)),
				rule(match(prefix("/match/prefix/")), backend("infra-backend-v1", 8080)),
				rule(match(prefix("/match/prefix/one")), backend("infra-backend-v2", 8080)))),
			gateway:   "same-namespace",
			accepted:  gatewayAcceptedWant,
			listeners: []listenerWant{healthy("http", 1)},
			routes:    []routeWant{accepted(infraNS, "path-matching-order")},
			served: func(c *cluster) *ir.Gateway {
				source := func(idx int) ir.RuleSource { return c.source(infraNS, "path-matching-order", idx) }
				return sameNamespaceRules(
					servedRule(source(0), anyHost, []ir.Match{matchExact("/match")}, v1),
					servedRule(source(1), anyHost, []ir.Match{matchExact("/match/exact")}, v2),
					servedRule(source(2), anyHost, []ir.Match{matchExact("/match/exact/one")}, v3),
					// as written: a prefix matches whole segments, which the
					// compile step knows
					servedRule(source(3), anyHost, []ir.Match{matchPrefix("/match/")}, v3),
					servedRule(source(4), anyHost, []ir.Match{matchPrefix("/match/prefix/")}, v1),
					servedRule(source(5), anyHost, []ir.Match{matchPrefix("/match/prefix/one")}, v2))
			},
		},
	})
}
