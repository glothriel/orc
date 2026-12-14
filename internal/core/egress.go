package core

import (
	"context"
	"net/http"
)

// Egress is the way out of a worker for work that must not hold
// credentials (an agent in a sandbox): an HTTP request to a named proxy
// (for example "anthropic" or "git") travels from the worker to the CP over
// the CP-worker transport, and the CP sends it on with its own credentials.

// EgressTunnel is the worker side: it carries one HTTP exchange to the CP,
// with the access of the sandboxed command it comes from (the worker
// vouches for it). The request's URL holds only the path and query; the
// CP decides the host. The caller closes the response body. Without a
// connection to the CP it returns ErrNotConnected.
type EgressTunnel interface {
	RoundTrip(ctx context.Context, proxy string, access SandboxAccess, req *http.Request) (*http.Response, error)
}

// EgressHandler is the CP side: it answers one request of an
// authenticated worker, within access. An error means no response was
// produced; a refusal is a response (for example 403).
type EgressHandler interface {
	Egress(ctx context.Context, workerID, proxy string, access SandboxAccess, req *http.Request) (*http.Response, error)
}

// EgressServer is the transport's CP side for egress: it passes requests
// arriving from workers to h. Call before the transport serves.
type EgressServer interface {
	HandleEgress(h EgressHandler)
}
