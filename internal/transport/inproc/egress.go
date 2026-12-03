package inproc

import (
	"context"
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

// Egress returns the egress tunnel of an edge.
func (h *Hub) Egress(edgeID string) core.EgressTunnel {
	return egressClient{hub: h, edgeID: edgeID}
}

type egressClient struct {
	hub    *Hub
	edgeID string
}

// RoundTrip passes the request to the hub's egress handler as the edge.
func (c egressClient) RoundTrip(ctx context.Context, service string, access core.SandboxAccess, req *http.Request) (*http.Response, error) {
	c.hub.mu.Lock()
	handler := c.hub.egress
	c.hub.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("egress: %w", core.ErrNotConnected)
	}
	resp, err := handler.Egress(ctx, c.edgeID, service, access, req.Clone(ctx))
	if err != nil {
		return nil, fmt.Errorf("egress %s: %w", service, err)
	}
	return resp, nil
}
