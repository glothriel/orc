// Package inproc is the in-process CP <-> worker transport on Go channels,
// used by orc dev and by tests. It implements core.WorkerServer (Hub) and
// core.CPClient (Client) with the same semantics as the gRPC transport.
package inproc

import (
	"context"
	"fmt"
	"sync"

	"orc/internal/core"
)

// conn is one worker connection with an unbounded inbox.
type conn struct {
	mu     sync.Mutex
	queue  []core.CPMessage
	wake   chan struct{}
	closed bool
}

func newConn() *conn { return &conn{wake: make(chan struct{})} }

func (c *conn) push(msg core.CPMessage) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.queue = append(c.queue, msg)
	close(c.wake)
	c.wake = make(chan struct{})
	return true
}

func (c *conn) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.wake)
	}
}

func (c *conn) pop(ctx context.Context) (core.CPMessage, error) {
	for {
		c.mu.Lock()
		if len(c.queue) > 0 {
			msg := c.queue[0]
			c.queue = c.queue[1:]
			c.mu.Unlock()
			return msg, nil
		}
		if c.closed {
			c.mu.Unlock()
			return core.CPMessage{}, fmt.Errorf("recv: %w", core.ErrNotConnected)
		}
		wake := c.wake
		c.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return core.CPMessage{}, fmt.Errorf("recv: %w", ctx.Err())
		}
	}
}

// Hub is the CP side: it accepts in-process clients.
type Hub struct {
	mu      sync.Mutex
	handler core.WorkerHandler
	conns   map[string]*conn
	serving chan struct{}
	egress  core.EgressHandler
	bundles core.PluginBundleHandler
}

var _ core.PluginBundleServer = (*Hub)(nil)

// HandlePluginBundles sets the CP's handler of PluginBundles.
func (h *Hub) HandlePluginBundles(handler core.PluginBundleHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bundles = handler
}

// NewHub returns a hub that is not serving yet.
func NewHub() *Hub {
	return &Hub{conns: map[string]*conn{}, serving: make(chan struct{})}
}

// Serve accepts clients until ctx is done, then disconnects all of them.
func (h *Hub) Serve(ctx context.Context, handler core.WorkerHandler) error {
	h.mu.Lock()
	h.handler = handler
	close(h.serving)
	h.mu.Unlock()
	<-ctx.Done()
	h.mu.Lock()
	h.handler = nil
	h.serving = make(chan struct{})
	conns := h.conns
	h.conns = map[string]*conn{}
	h.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
	return nil
}

// SendTo queues a message for a connected worker.
func (h *Hub) SendTo(_ context.Context, workerID string, msg core.CPMessage) error {
	h.mu.Lock()
	c, ok := h.conns[workerID]
	h.mu.Unlock()
	if !ok || !c.push(msg) {
		return fmt.Errorf("send to %s: %w", workerID, core.ErrNotConnected)
	}
	return nil
}

// Client returns a new worker-side client of the hub.
func (h *Hub) Client() *Client {
	return &Client{hub: h}
}

// Client is the worker side of the in-process transport.
type Client struct {
	hub  *Hub
	mu   sync.Mutex
	id   string
	conn *conn
}

// Connect registers the worker with the CP, waiting while the CP does not
// serve; an earlier connection of the same worker is replaced.
func (c *Client) Connect(ctx context.Context, reg core.WorkerInfo) error {
	c.closeConn(ctx)
	h := c.hub
	h.mu.Lock()
	for h.handler == nil {
		serving := h.serving
		h.mu.Unlock()
		select {
		case <-serving:
		case <-ctx.Done():
			return fmt.Errorf("connect %s: %w", reg.ID, ctx.Err())
		}
		h.mu.Lock()
	}
	handler := h.handler
	old := h.conns[reg.ID]
	nc := newConn()
	h.conns[reg.ID] = nc
	h.mu.Unlock()
	if old != nil {
		old.close()
	}
	c.mu.Lock()
	c.id, c.conn = reg.ID, nc
	c.mu.Unlock()
	reg.Connected = true
	if err := handler.Connected(ctx, reg); err != nil {
		c.closeConn(ctx)
		return fmt.Errorf("connect %s: %w", reg.ID, err)
	}
	return nil
}

func (c *Client) current() (*conn, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn, c.id
}

// PluginBundles asks the hub's handler for the worker files; it fails when
// the CP does not serve or has no handler.
func (c *Client) PluginBundles(ctx context.Context, have map[string]string) ([]core.PluginBundle, error) {
	c.hub.mu.Lock()
	handler := c.hub.bundles
	serving := c.hub.handler != nil
	c.hub.mu.Unlock()
	if !serving || handler == nil {
		return nil, fmt.Errorf("plugin bundles: %w", core.ErrNotConnected)
	}
	b, err := handler.PluginBundles(ctx, have)
	if err != nil {
		return nil, fmt.Errorf("plugin bundles: %w", err)
	}
	return b, nil
}

// Recv returns the next message from the CP.
func (c *Client) Recv(ctx context.Context) (core.CPMessage, error) {
	cn, _ := c.current()
	if cn == nil {
		return core.CPMessage{}, fmt.Errorf("recv: %w", core.ErrNotConnected)
	}
	return cn.pop(ctx)
}

// Send delivers a message to the CP handler.
func (c *Client) Send(ctx context.Context, msg core.WorkerMessage) error {
	cn, id := c.current()
	h := c.hub
	h.mu.Lock()
	handler := h.handler
	live := cn != nil && h.conns[id] == cn
	h.mu.Unlock()
	if !live || handler == nil {
		return fmt.Errorf("send: %w", core.ErrNotConnected)
	}
	if err := handler.Message(ctx, id, msg); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// Close disconnects the client.
func (c *Client) Close() error {
	c.closeConn(context.Background())
	return nil
}

func (c *Client) closeConn(ctx context.Context) {
	c.mu.Lock()
	cn, id := c.conn, c.id
	c.conn = nil
	c.mu.Unlock()
	if cn == nil {
		return
	}
	cn.close()
	h := c.hub
	h.mu.Lock()
	handler := h.handler
	mine := h.conns[id] == cn
	if mine {
		delete(h.conns, id)
	}
	h.mu.Unlock()
	if mine && handler != nil {
		handler.Disconnected(ctx, id)
	}
}
