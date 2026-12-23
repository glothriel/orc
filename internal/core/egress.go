package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// Egress is the way out of a worker for work that must not hold
// credentials (an agent in a sandbox): an HTTP request to a named proxy
// (for example "anthropic" or "git") travels from the worker to the CP over
// the CP-worker transport, and the CP sends it on with its own credentials.

// EgressTunnel is the worker side: it carries one HTTP exchange to the CP,
// with the access of the sandboxed command it comes from (the worker
// vouches for it). The request's URL holds the path and query and, for a request
// made through HTTPS_PROXY, the original host (URL.Host), which the CP
// sets on the request before the proxy sees it; otherwise the CP decides
// the host. The caller closes the response body. Without a
// connection to the CP it returns ErrNotConnected.
type EgressTunnel interface {
	RoundTrip(ctx context.Context, proxy string, access JobGrant, req *http.Request) (*http.Response, error)
	// ToolRoundTrip carries the request of a tool call: the job, the tool and
	// its parameters are those of the ToolCall in ctx (WithToolCall); the CP
	// checks them against the job's grant. Without a ToolCall in ctx it
	// returns ErrNoToolCall.
	ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error)
}

// ErrNoToolCall means a tool request was made outside a tool call.
var ErrNoToolCall = errors.New("not in a tool call")

// ToolCall identifies one call of a granted tool: the job it works for, the
// tool and the tool's parameters as the job's grant holds them.
type ToolCall struct {
	Job    string
	Tool   string
	Params json.RawMessage
}

type toolCallKey struct{}

// WithToolCall returns ctx carrying the tool call.
func WithToolCall(ctx context.Context, tc ToolCall) context.Context {
	return context.WithValue(ctx, toolCallKey{}, tc)
}

// ToolCallFrom returns the tool call of ctx, if any.
func ToolCallFrom(ctx context.Context) (ToolCall, bool) {
	tc, ok := ctx.Value(toolCallKey{}).(ToolCall)
	return tc, ok
}

// EgressHandler is the CP side: it answers one request of an
// authenticated worker, within access. An error means no response was
// produced; a refusal is a response (for example 403).
type EgressHandler interface {
	Egress(ctx context.Context, workerID, proxy string, access JobGrant, req *http.Request) (*http.Response, error)
}

// EgressServer is the transport's CP side for egress: it passes requests
// arriving from workers to h. Call before the transport serves.
type EgressServer interface {
	HandleEgress(h EgressHandler)
}
