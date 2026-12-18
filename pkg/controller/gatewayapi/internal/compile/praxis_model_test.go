package compile

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	praxisv1alpha1 "github.com/praxis-proxy/gateway-controller/api/praxis/v1alpha1"
)

// a model of how praxis v0.8.0 (git c3d2ae3) runs the filters this package
// emits, after its source under crates/: the router in
// filter/src/builtins/http/traffic_management/router (mod.rs, matching.rs)
// and filter/src/path_match.rs; the headers and static_response
// filters under filter/src/builtins/http; filter/src/pipeline/http.rs
// and filter/src/condition/request.rs for how a pipeline and its conditions
// run; and protocol/src/http/pingora/handler/request_filter/pipeline.rs for
// when request header changes apply. it reads only the emitted spec, so it
// shares nothing with the code under test

// request has header names in any case, one value each
type request struct {
	// host is the Host header as sent, and empty when there is none
	host    string
	path    string
	headers map[string]string
	// method is GET when empty
	method string
}

// outcome is what the client gets: a status answered by the proxy, or a
// forward to one of a cluster's endpoints
type outcome struct {
	status    int
	endpoints []string
}

func (o outcome) String() string {
	if o.status != 0 {
		return fmt.Sprintf("status %d", o.status)
	}
	return fmt.Sprintf("forward to %v", o.endpoints)
}

// modelFilter is one filter of a listener's pipeline, with its own config decoded
type modelFilter struct {
	name, kind string
	// tag is the selected_upstream application_protocol the filter is gated on
	tag string
	// methods gate the filter on the request's method, in any case
	methods []string

	headers  modelHeaders
	router   *modelRouter
	clusters []modelCluster
	status   int
}

// modelHeaders is a headers filter's config
type modelHeaders struct {
	RequestSet     []modelHeader `json:"request_set"`
	RequestAdd     []modelHeader `json:"request_add"`
	RequestRemove  []string      `json:"request_remove"`
	ResponseSet    []modelHeader `json:"response_set"`
	ResponseAdd    []modelHeader `json:"response_add"`
	ResponseRemove []string      `json:"response_remove"`
}

type modelHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type modelRoute struct {
	Host       *string           `json:"host"`
	Path       *string           `json:"path"`
	PathPrefix *string           `json:"path_prefix"`
	Headers    map[string]string `json:"headers"`
	Cluster    string            `json:"cluster"`
}

type modelRouter struct {
	MultiLevel bool         `json:"multi_level_subdomain_matching"`
	Routes     []modelRoute `json:"routes"`
	// sorted is the order the router walks its routes in
	sorted []modelRoute
}

type modelCluster struct {
	Name string `json:"name"`
	// each endpoint is a string, of weight one, or a map
	Endpoints []json.RawMessage `json:"endpoints"`
	HTTP      struct {
		ApplicationProtocol string `json:"application_protocol"`
	} `json:"http"`
	members []modelEndpoint
}

type modelEndpoint struct {
	Address string `json:"address"`
	Weight  int    `json:"weight"`
}

// strictDecode fails on keys the model does not know, as praxis fails on
// keys it does not know
func strictDecode(raw []byte, into any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// decodePipeline returns the listener's pipeline: the filters of its chains in order
func decodePipeline(spec *praxisv1alpha1.ProxySpec, listener *praxisv1alpha1.Listener) ([]modelFilter, error) {
	var filters []modelFilter
	for _, name := range listener.FilterChains {
		at := slices.IndexFunc(spec.FilterChains, func(chain praxisv1alpha1.ProxyFilterChain) bool { return chain.Name == name })
		if at < 0 {
			return nil, fmt.Errorf("listener %q references unknown chain %q", listener.Name, name)
		}
		if len(spec.FilterChains[at].Conditions) > 0 {
			return nil, fmt.Errorf("chain %q has conditions, which the model does not know", name)
		}
		for _, entry := range spec.FilterChains[at].Filters {
			filter, err := decodeFilter(&entry)
			if err != nil {
				return nil, fmt.Errorf("chain %q: filter %q: %w", name, entry.Name, err)
			}
			filters = append(filters, filter)
		}
	}
	return filters, nil
}

func decodeFilter(entry *praxisv1alpha1.FilterEntry) (modelFilter, error) {
	if entry.InlineFilter == nil || entry.InlineFilter.Config == nil || entry.Ref != nil ||
		len(entry.ResponseConditions) > 0 || entry.FailureMode != nil {
		return modelFilter{}, fmt.Errorf("not a plain inline filter")
	}
	filter := modelFilter{name: entry.Name, kind: entry.InlineFilter.Type}
	var err error
	if filter.tag, filter.methods, err = conditionGate(entry.Conditions); err != nil {
		return modelFilter{}, err
	}
	raw := entry.InlineFilter.Config.Raw
	switch filter.kind {
	case "headers":
		err = strictDecode(raw, &filter.headers)
	case "router":
		filter.router = &modelRouter{}
		if err = strictDecode(raw, filter.router); err == nil {
			filter.router.sort()
		}
	case "load_balancer":
		var config struct {
			Clusters []modelCluster `json:"clusters"`
		}
		if err = strictDecode(raw, &config); err == nil {
			filter.clusters, err = decodeClusters(config.Clusters)
		}
	case "static_response":
		var config struct {
			Status  int           `json:"status"`
			Headers []modelHeader `json:"headers"`
			Body    *string       `json:"body"`
		}
		err = strictDecode(raw, &config)
		filter.status = config.Status
	default:
		err = fmt.Errorf("type %q, which the model does not know", filter.kind)
	}
	return filter, err
}

// conditionGate returns the tag or the methods a filter is gated on, none
// for no condition, and fails on any other condition
func conditionGate(conditions []praxisv1alpha1.RequestCondition) (string, []string, error) {
	if len(conditions) == 0 {
		return "", nil, nil
	}
	when := conditions[0].When
	if len(conditions) > 1 || conditions[0].Unless != nil || when == nil ||
		when.BoundUpstream != nil || when.GRPC != nil || when.Path != nil || when.PathPrefix != nil ||
		len(when.Headers)+len(when.HeadersPresent) > 0 || (when.SelectedUpstream == nil) == (len(when.Methods) == 0) {
		return "", nil, fmt.Errorf("a condition the model does not know")
	}
	if when.SelectedUpstream != nil {
		if when.SelectedUpstream.ApplicationProtocol == nil || when.SelectedUpstream.ApplicationProvider != nil {
			return "", nil, fmt.Errorf("a selected_upstream condition the model does not know")
		}
		return *when.SelectedUpstream.ApplicationProtocol, nil, nil
	}
	return "", when.Methods, nil
}

func decodeClusters(clusters []modelCluster) ([]modelCluster, error) {
	for at := range clusters {
		for _, raw := range clusters[at].Endpoints {
			member := modelEndpoint{Weight: 1}
			if err := json.Unmarshal(raw, &member.Address); err != nil {
				if err := strictDecode(raw, &member); err != nil {
					return nil, fmt.Errorf("cluster %q: endpoint %s: %w", clusters[at].Name, raw, err)
				}
			}
			clusters[at].members = append(clusters[at].members, member)
		}
	}
	return clusters, nil
}

// serve runs filters in order until one answers, skipping those whose
// condition is false
func serve(filters []modelFilter, req request) (outcome, error) {
	ran, err := run(filters, req)
	if err != nil {
		return outcome{}, err
	}
	return outcome{status: ran.status, endpoints: ran.endpoints}, nil
}

func (req request) verb() string {
	if req.method == "" {
		return "GET"
	}
	return req.method
}

// headerLine is one line of a header block, named in lower case
type headerLine struct {
	name, value string
}

type headerBlock []headerLine

func (block headerBlock) values(name string) []string {
	var values []string
	for _, line := range block {
		if line.name == name {
			values = append(values, line.value)
		}
	}
	return values
}

// requestBlock is the header block a request arrives with
func (req request) block() headerBlock {
	var block headerBlock
	if req.host != "" {
		block = append(block, headerLine{name: "host", value: req.host})
	}
	for _, name := range slices.Sorted(maps.Keys(req.headers)) {
		block = append(block, headerLine{name: asciiLower(name), value: req.headers[name]})
	}
	return block
}

// exchange is what praxis does with a request: answer it, or send it to an
// upstream
type exchange struct {
	// status is set when praxis answers
	status int
	// cluster is where praxis forwards otherwise
	cluster   string
	endpoints []string
}

// pendingRequest is the request header changes filters queue, which praxis
// applies after the pipeline: every remove, then every set, then the extras
type pendingRequest struct {
	remove []string
	set    []headerLine
	extras []headerLine
}

// queue is what a headers filter's request hook does; an add joins a queued
// set of its name, or the request's own lines, and is an extra otherwise
func (pending *pendingRequest) queue(config *modelHeaders, received headerBlock) {
	for _, name := range config.RequestRemove {
		pending.remove = append(pending.remove, asciiLower(name))
	}
	for _, header := range config.RequestSet {
		pending.set = append(pending.set, headerLine{name: asciiLower(header.Name), value: header.Value})
	}
	for _, header := range config.RequestAdd {
		name := asciiLower(header.Name)
		queued := lastLine(pending.set, name)
		existing := received.values(name)
		switch {
		case queued >= 0:
			if visibleASCII(pending.set[queued].value) {
				pending.set[queued].value += "," + header.Value
				continue
			}
		case slices.Contains(pending.remove, name):
		case len(existing) > 0 && !slices.ContainsFunc(existing, func(value string) bool { return !visibleASCII(value) }):
			pending.set = append(pending.set, headerLine{name: name, value: strings.Join(existing, ",") + "," + header.Value})
			continue
		}
		pending.extras = append(pending.extras, headerLine{name: name, value: header.Value})
	}
}

// value is what the router reads for a routed header: one pending value, a
// removal, or nothing pending; two different values fail the request
func (pending *pendingRequest) value(name string) (string, bool, bool, error) {
	var values []string
	if at := lastLine(pending.set, name); at >= 0 {
		values = append(values, pending.set[at].value)
	}
	for _, line := range pending.extras {
		if line.name == name {
			values = append(values, line.value)
		}
	}
	if len(values) == 0 {
		return "", slices.Contains(pending.remove, name), false, nil
	}
	if slices.ContainsFunc(values, func(value string) bool { return value != values[0] }) {
		return "", false, false, fmt.Errorf("header %q has two pending values", name)
	}
	return values[0], false, true, nil
}

func lastLine(lines []headerLine, name string) int {
	for at, line := range slices.Backward(lines) {
		if line.name == name {
			return at
		}
	}
	return -1
}

// run takes a request through the pipeline as praxis would
func run(filters []modelFilter, req request) (exchange, error) {
	received := req.block()
	pending := &pendingRequest{}
	var ran exchange
	tag, balanced := "", false
	for at := range filters {
		filter := &filters[at]
		// false until a load balancer has published the selected cluster's tag
		if filter.tag != "" && filter.tag != tag {
			continue
		}
		if len(filter.methods) > 0 && !slices.ContainsFunc(filter.methods, func(method string) bool { return asciiEqualFold(method, req.verb()) }) {
			continue
		}
		switch filter.kind {
		case "headers":
			pending.queue(&filter.headers, received)
		case "router":
			picked, err := filter.router.pick(req, pending)
			if err != nil {
				return exchange{status: 500}, nil
			}
			if picked == nil {
				return exchange{status: 404}, nil
			}
			ran.cluster = picked.Cluster
		case "load_balancer":
			at := slices.IndexFunc(filter.clusters, func(candidate modelCluster) bool { return candidate.Name == ran.cluster })
			if at < 0 {
				return exchange{}, fmt.Errorf("load balancer has no cluster %q", ran.cluster)
			}
			tag, balanced = filter.clusters[at].HTTP.ApplicationProtocol, true
			for _, member := range filter.clusters[at].members {
				ran.endpoints = append(ran.endpoints, member.Address)
			}
		case "static_response":
			answer := exchange{status: filter.status}
			return answer, nil
		}
	}
	if !balanced {
		return exchange{}, fmt.Errorf("pipeline ended without an answer or a cluster")
	}
	return ran, nil
}

// length is the path length the router sorts and ranks a route by: a prefix
// counts without one trailing slash, and the root counts one
func (r *modelRoute) length() int {
	if r.Path != nil {
		return len(*r.Path)
	}
	return max(len(strings.TrimSuffix(*r.PathPrefix, "/")), 1)
}

func (r *modelRoute) exact() bool {
	return r.Path != nil
}

// sort orders the routes as the router does when it is built: stably, by
// path length with the longest first, and exact before prefix at equal length
func (router *modelRouter) sort() {
	router.sorted = slices.Clone(router.Routes)
	slices.SortStableFunc(router.sorted, func(left, right modelRoute) int {
		if left.length() != right.length() {
			return right.length() - left.length()
		}
		return boolRank(right.exact()) - boolRank(left.exact())
	})
}

// pick replaces the best match only with a strictly greater (exact, length,
// constraints), and stops at a match shorter than the best
func (router *modelRouter) pick(req request, pending *pendingRequest) (*modelRoute, error) {
	// the router reads the pending state of every header a route names first
	states := map[string]pendingState{}
	for at := range router.Routes {
		for name := range router.Routes[at].Headers {
			value, removed, set, err := pending.value(asciiLower(name))
			if err != nil {
				return nil, err
			}
			states[asciiLower(name)] = pendingState{value: value, removed: removed, set: set}
		}
	}
	var best *modelRoute
	var bestRank [3]int
	for at := range router.sorted {
		candidate := &router.sorted[at]
		if !candidate.matches(req, states, router.MultiLevel) {
			continue
		}
		constraints := len(candidate.Headers)
		if candidate.Host != nil {
			constraints++
		}
		rank := [3]int{boolRank(candidate.exact()), candidate.length(), constraints}
		if best == nil || slices.Compare(rank[:], bestRank[:]) > 0 {
			best, bestRank = candidate, rank
		}
		if candidate.length() < bestRank[1] {
			break
		}
	}
	return best, nil
}

// pendingState is a routed header as earlier filters left it
type pendingState struct {
	value        string
	removed, set bool
}

func (r *modelRoute) matches(req request, states map[string]pendingState, multiLevel bool) bool {
	if r.Path != nil {
		if req.path != *r.Path {
			return false
		}
	} else {
		// one trailing slash of the prefix is dropped, and the rest must end on a segment
		prefix := strings.TrimSuffix(*r.PathPrefix, "/")
		if prefix != "" && req.path != prefix && !strings.HasPrefix(req.path, prefix+"/") {
			return false
		}
	}
	if r.Host != nil && (req.host == "" || !modelHostMatches(*r.Host, req.host, multiLevel)) {
		return false
	}
	for name, want := range r.Headers {
		// the router sees what earlier filters queued before it sees the request
		state := states[asciiLower(name)]
		got, found := state.value, state.set
		if !state.set && !state.removed {
			got, found = req.header(name)
		}
		if !found || got != want {
			return false
		}
	}
	return true
}

// header looks a name up as http.HeaderMap does, in any ascii case; a value
// the router cannot read as visible ascii never matches
func (req request) header(name string) (string, bool) {
	for sent, value := range req.headers {
		if asciiEqualFold(sent, name) {
			return value, visibleASCII(value)
		}
	}
	return "", false
}

func visibleASCII(value string) bool {
	for at := range len(value) {
		if (value[at] < ' ' || value[at] > '~') && value[at] != '\t' {
			return false
		}
	}
	return true
}

// modelHostMatches compares a route host with a request Host header, which
// first loses its port and one trailing dot
func modelHostMatches(pattern, host string, multiLevel bool) bool {
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end >= 0 {
			host = host[:end+1]
		}
	} else {
		host, _, _ = strings.Cut(host, ":")
	}
	host = strings.TrimSuffix(host, ".")
	suffix, wildcard := strings.CutPrefix(pattern, "*.")
	if !wildcard {
		return asciiEqualFold(host, strings.TrimSuffix(pattern, "."))
	}
	suffix = "." + asciiLower(strings.TrimSuffix(suffix, "."))
	if len(host) <= len(suffix) || !asciiEqualFold(host[len(host)-len(suffix):], suffix) {
		return false
	}
	return multiLevel || !strings.Contains(host[:len(host)-len(suffix)], ".")
}

// asciiLower and asciiEqualFold fold case as the router does: bytewise, in
// ascii only
func asciiLower(text string) string {
	lowered := []byte(text)
	for at := range lowered {
		lowered[at] = lowerByte(lowered[at])
	}
	return string(lowered)
}

func asciiEqualFold(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	for at := range len(left) {
		if lowerByte(left[at]) != lowerByte(right[at]) {
			return false
		}
	}
	return true
}

func lowerByte(char byte) byte {
	if char >= 'A' && char <= 'Z' {
		return char + 'a' - 'A'
	}
	return char
}
