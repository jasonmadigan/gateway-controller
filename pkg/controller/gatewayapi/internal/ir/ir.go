// Package ir is the form a Gateway takes between Gateway API resources and
// Praxis configuration: what it serves once routes are attached and
// references resolved, with nothing specific to Praxis in it.
package ir

import "time"

// Gateway is what one Gateway serves.
type Gateway struct {
	// Ports are the serving ports in ascending order.
	Ports []Port
}

// Port merges the valid listeners that share a port number.
type Port struct {
	// Number is the listener port, which is also the Service port.
	Number int32
	// Protocol is shared by every listener on the port.
	Protocol Protocol
	// Listeners are in Gateway spec order and never empty.
	Listeners []Listener
}

// Protocol is the protocol a port serves.
type Protocol string

const (
	ProtocolHTTP Protocol = "HTTP"
)

// Listener is one valid Gateway listener.
type Listener struct {
	Name string
	// Hostname is empty when the listener matches any host.
	Hostname string
	// Rules belong to the routes attached to this listener.
	Rules []Rule
}

// Rule is one HTTPRoute rule as attached to one listener.
type Rule struct {
	Source RuleSource
	// Hostnames are the effective hostnames on this listener and are never
	// empty. An empty string matches any host.
	Hostnames []string
	// Matches are ORed and never empty.
	Matches []Match
	Backend Backend
}

// RuleSource identifies a rule and carries what precedence between rules needs.
type RuleSource struct {
	Namespace string
	Name      string
	// Created is the route's creation time.
	Created time.Time
	// Index is the rule's position in the route.
	Index int
}

// Match is one HTTPRouteMatch. Its parts are ANDed.
type Match struct {
	Path PathMatch
	// Method is upper case, or empty when any method matches.
	Method string
	// Headers are exact matches. Names are lower case and unique.
	Headers []HeaderMatch
}

// PathMatchType says how a path is compared.
type PathMatchType string

const (
	PathExact  PathMatchType = "Exact"
	PathPrefix PathMatchType = "PathPrefix"
)

// PathMatch compares the request path. A prefix matches whole segments.
type PathMatch struct {
	Type  PathMatchType
	Value string
}

// HeaderMatch requires a request header to have exactly this value.
type HeaderMatch struct {
	Name  string
	Value string
}

// Backend is where a rule's requests go. A rule is answered in exactly one
// way: a non-zero Status is answered
// directly, else requests are forwarded to Groups.
type Backend struct {
	// Status is answered directly, with nothing forwarded, when not zero.
	Status int
	// Groups share requests in proportion to their weights.
	Groups []EndpointGroup
}

// EndpointGroup is the ready endpoints behind one backend reference.
type EndpointGroup struct {
	// Weight is positive. References with zero weight are left out.
	Weight int32
	// Endpoints are unique within the group and never empty.
	Endpoints []Endpoint
}

// Endpoint is one address a request can be forwarded to.
type Endpoint struct {
	// Address is an IPv4 or IPv6 literal.
	Address string
	Port    int32
}
