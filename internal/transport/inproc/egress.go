package inproc

import (
	"context"
	"fmt"
	"net/http"

	"orc/internal/core"
)

var (
	_ core.EgressServer = (*Hub)(nil)
	_ core.EgressTunnel = (*Client)(nil)
)

// HandleEgress sets the CP's egress handler.
func (h *Hub) HandleEgress(handler core.EgressHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.egress = handler
}

// RoundTrip passes the request to the hub's egress handler as the
// connected edge.
func (c *Client) RoundTrip(ctx context.Context, service string, req *http.Request) (*http.Response, error) {
	cn, id := c.current()
	h := c.hub
	h.mu.Lock()
	handler := h.egress
	live := cn != nil && h.conns[id] == cn
	h.mu.Unlock()
	if !live {
		return nil, fmt.Errorf("egress: %w", core.ErrNotConnected)
	}
	if handler == nil {
		return nil, fmt.Errorf("egress: not served")
	}
	resp, err := handler.Egress(ctx, id, service, req.Clone(ctx))
	if err != nil {
		return nil, fmt.Errorf("egress %s: %w", service, err)
	}
	return resp, nil
}
