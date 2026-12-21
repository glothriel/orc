package inproc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"orc/internal/core"
)

var (
	_ core.EgressServer = (*Hub)(nil)
	_ core.EgressTunnel = egressClient{}
)

// HandleEgress sets the CP's egress handler.
func (h *Hub) HandleEgress(handler core.EgressHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.egress = handler
}

// Egress returns the egress tunnel of a worker.
func (h *Hub) Egress(workerID string) core.EgressTunnel {
	return egressClient{hub: h, workerID: workerID}
}

type egressClient struct {
	hub      *Hub
	workerID string
}

// RoundTrip passes the request to the hub's egress handler as the worker.
func (c egressClient) RoundTrip(ctx context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	c.hub.mu.Lock()
	handler := c.hub.egress
	c.hub.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("egress: %w", core.ErrNotConnected)
	}
	resp, err := handler.Egress(ctx, c.workerID, proxy, access, req.Clone(ctx))
	if err != nil {
		return nil, fmt.Errorf("egress %s: %w", proxy, err)
	}
	return resp, nil
}

// ToolRoundTrip passes the request of the tool call in ctx to the hub's
// egress handler as the worker.
func (c egressClient) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	tc, ok := core.ToolCallFrom(ctx)
	if !ok {
		return nil, fmt.Errorf("egress %s: %w", proxy, core.ErrNoToolCall)
	}
	settings := map[string]any{}
	if len(tc.Params) > 0 {
		if err := json.Unmarshal(tc.Params, &settings); err != nil {
			return nil, fmt.Errorf("egress settings: %w", err)
		}
	}
	return c.RoundTrip(ctx, proxy, core.JobGrant{Job: tc.Job, Tool: tc.Tool, Access: map[string]map[string]any{proxy: settings}}, req)
}
