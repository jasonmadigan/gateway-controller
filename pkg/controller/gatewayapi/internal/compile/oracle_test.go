package compile

import (
	"slices"
	"strings"
	"time"

	"github.com/praxis-proxy/gateway-controller/pkg/controller/gatewayapi/internal/ir"
)

// an oracle for the rule gateway api serves a request from, evaluated per
// request over the rules as written; it shares nothing with the code under
// test, and compares hostnames label by label and paths segment by segment

// oracleHit is a rule match that fits a request on one of the rule's hostnames
type oracleHit struct {
	rule *ir.Rule

	exactHost  bool
	hostLength int
	exactPath  bool
	pathLength int
	method     bool
	headers    int
	created    time.Time
	// route is "namespace/name", which gateway api orders alphabetically
	route      string
	ruleIndex  int
	matchIndex int
}

// before reports whether Gateway API prefers hit: the most specific hostname,
// then an exact path, then the longest prefix, then a method, then the most
// header matches, then the oldest route, then "namespace/name" in alphabetical
// order, then rule and match order
func (hit oracleHit) before(other oracleHit) bool {
	switch {
	case hit.exactHost != other.exactHost:
		return hit.exactHost
	case hit.hostLength != other.hostLength:
		return hit.hostLength > other.hostLength
	case hit.exactPath != other.exactPath:
		return hit.exactPath
	case hit.pathLength != other.pathLength:
		return hit.pathLength > other.pathLength
	case hit.method != other.method:
		return hit.method
	case hit.headers != other.headers:
		return hit.headers > other.headers
	case !hit.created.Equal(other.created):
		return hit.created.Before(other.created)
	case hit.route != other.route:
		return hit.route < other.route
	case hit.ruleIndex != other.ruleIndex:
		return hit.ruleIndex < other.ruleIndex
	default:
		return hit.matchIndex < other.matchIndex
	}
}

// oracle returns the rule a port serves a request from, nil when no rule
// fits. skip says which rules of which listeners are not served
func oracle(port *ir.Port, skip func(listener string, source ir.RuleSource) bool, req request) *ir.Rule {
	if best := oracleBest(port, skip, req); best != nil {
		return best.rule
	}
	return nil
}

// oracleBest is the rule match a port serves a request from, nil for none:
// gateway api gives the request to the most specific listener whose hostname
// fits it, and serves it from that listener's routes alone
func oracleBest(port *ir.Port, skip func(listener string, source ir.RuleSource) bool, req request) *oracleHit {
	at, found := oracleListener(port, req.host)
	if !found {
		return nil
	}
	listener := &port.Listeners[at]
	var best *oracleHit
	for number := range listener.Rules {
		rule := &listener.Rules[number]
		if skip(listener.Name, rule.Source) {
			continue
		}
		for _, hit := range oracleHits(rule, req) {
			if best == nil || hit.before(*best) {
				best = &hit
			}
		}
	}
	return best
}

func oracleHits(rule *ir.Rule, req request) []oracleHit {
	var hits []oracleHit
	for _, hostname := range rule.Hostnames {
		if !oracleHostFits(hostname, req.host) {
			continue
		}
		for number, match := range rule.Matches {
			// methods are compared as they are written
			if !oraclePathFits(match.Path, req.path) || !oracleHeadersFit(match.Headers, req) ||
				match.Method != "" && match.Method != req.verb() {
				continue
			}
			hits = append(hits, oracleHit{
				rule:       rule,
				exactHost:  hostname != "" && !strings.HasPrefix(hostname, "*"),
				hostLength: len(hostname),
				exactPath:  match.Path.Type == ir.PathExact,
				pathLength: len(match.Path.Value),
				method:     match.Method != "",
				headers:    len(match.Headers),
				created:    rule.Source.Created,
				route:      rule.Source.Namespace + "/" + rule.Source.Name,
				ruleIndex:  rule.Source.Index,
				matchIndex: number,
			})
		}
	}
	return hits
}

// oracleHostFits takes the host without its port, one trailing dot or case,
// and a wildcard for one or more labels
func oracleHostFits(hostname, sent string) bool {
	if hostname == "" {
		return true
	}
	if sent == "" {
		return false
	}
	name, _, _ := strings.Cut(asciiLower(sent), ":")
	got := strings.Split(strings.TrimSuffix(name, "."), ".")
	want := strings.Split(hostname, ".")
	if want[0] != "*" {
		return slices.Equal(got, want)
	}
	want = want[1:]
	return len(got) > len(want) && slices.Equal(got[len(got)-len(want):], want)
}

// oraclePathFits fits a prefix whose segments, less a trailing slash, start
// the path's
func oraclePathFits(match ir.PathMatch, path string) bool {
	if match.Type == ir.PathExact {
		return match.Value == path
	}
	want := strings.Split(strings.TrimSuffix(match.Value, "/"), "/")[1:]
	got := strings.Split(path, "/")[1:]
	return len(got) >= len(want) && slices.Equal(got[:len(want)], want)
}

func oracleHeadersFit(headers []ir.HeaderMatch, req request) bool {
	for _, header := range headers {
		fits := false
		for name, value := range req.headers {
			fits = fits || asciiLower(name) == header.Name && value == header.Value
		}
		if !fits {
			return false
		}
	}
	return true
}

// oracleListener is the listener gateway api gives a tls handshake or a
// request: the most specific whose hostname fits the sni or host, a wildcard
// standing for any number of labels, and the hostless one for none at all
func oracleListener(port *ir.Port, sni string) (int, bool) {
	best, found := 0, false
	for at := range port.Listeners {
		hostname := port.Listeners[at].Hostname
		if hostname != "" && (sni == "" || !oracleHostFits(hostname, sni)) {
			continue
		}
		if !found || oracleMoreSpecific(hostname, port.Listeners[best].Hostname) {
			best, found = at, true
		}
	}
	return best, found
}

// oracleMoreSpecific orders listener hostnames: exact, then the wildcard with
// more labels, then none
func oracleMoreSpecific(hostname, other string) bool {
	rank := func(name string) (bool, int) {
		if name == "" {
			return false, -1
		}
		return !strings.HasPrefix(name, "*."), strings.Count(name, ".")
	}
	exact, labels := rank(hostname)
	otherExact, otherLabels := rank(other)
	if exact != otherExact {
		return exact
	}
	return labels > otherLabels
}
