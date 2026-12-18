package compile

// headersConfig is the praxis headers filter
type headersConfig struct {
	RequestSet []headerValue `json:"request_set,omitempty"`
}

type headerValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
