// Package ir is the form a Gateway takes between Gateway API resources and
// Praxis configuration: what it serves, with nothing specific to Praxis in it.
package ir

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
}
