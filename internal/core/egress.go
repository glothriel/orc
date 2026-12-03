package core

import (
	"context"
	"net/http"
)

// Egress is the way out of an edge for work that must not hold
// credentials (an agent in a sandbox): an HTTP request to a named service
// (for example "anthropic" or "git") travels from the edge to the CP over
// the CP-edge transport, and the CP sends it on with its own credentials.

// EgressTunnel is the edge side: it carries one HTTP exchange to the CP.
// The request's URL holds only the path and query; the CP decides the
// host. The caller closes the response body. Without a connection to the
// CP it returns ErrNotConnected.
type EgressTunnel interface {
	RoundTrip(ctx context.Context, service string, req *http.Request) (*http.Response, error)
}

// EgressHandler is the CP side: it answers one request of an
// authenticated edge. An error means no response was produced; a refusal
// is a response (for example 403).
type EgressHandler interface {
	Egress(ctx context.Context, edgeID, service string, req *http.Request) (*http.Response, error)
}

// EgressServer is the transport's CP side for egress: it passes requests
// arriving from edges to h. Call before the transport serves.
type EgressServer interface {
	HandleEgress(h EgressHandler)
}
