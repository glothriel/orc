package grpctransport

import (
	"context"
	"fmt"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"

	"orc/internal/core"
	pb "orc/internal/transport/grpc/orcv1"
)

// Client is the worker side of the gRPC transport. TLS ends at a reverse
// proxy in v1, so the connection is plain gRPC.
type Client struct {
	addr   string
	token  string
	mu     sync.Mutex
	sendMu sync.Mutex
	cc     *grpc.ClientConn
	stream grpc.BidiStreamingClient[pb.ConnectRequest, pb.ConnectResponse]
	cancel context.CancelFunc
}

var _ core.CPClient = (*Client)(nil)

// NewClient returns a client of the CP at addr authenticating with token.
func NewClient(addr, token string) *Client {
	return &Client{addr: addr, token: token}
}

// Connect opens a new connection and stream and sends Register.
func (c *Client) Connect(ctx context.Context, reg core.WorkerInfo) error {
	_ = c.Close()
	cc, err := c.dial()
	if err != nil {
		return err
	}
	sctx, cancel := context.WithCancel(ctx)
	sctx = metadata.AppendToOutgoingContext(sctx, "authorization", "Bearer "+c.token)
	stream, err := pb.NewWorkerServiceClient(cc).Connect(sctx)
	if err != nil {
		cancel()
		_ = cc.Close()
		return fmt.Errorf("connect %s: %w", c.addr, err)
	}
	c.mu.Lock()
	c.cc, c.stream, c.cancel = cc, stream, cancel
	c.mu.Unlock()
	if err := c.Send(ctx, core.WorkerMessage{Register: &reg}); err != nil {
		_ = c.Close()
		return err
	}
	return nil
}

func (c *Client) dial() (*grpc.ClientConn, error) {
	cc, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: KeepaliveTime, Timeout: HeartbeatTimeout / 3, PermitWithoutStream: true}))
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", c.addr, err)
	}
	return cc, nil
}

// PluginBundles asks the CP for the worker files of script plugins on a
// connection of its own, which it closes: it comes before Connect.
func (c *Client) PluginBundles(ctx context.Context, have map[string]string) ([]core.PluginBundle, error) {
	cc, err := c.dial()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cc.Close() }()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
	resp, err := pb.NewWorkerServiceClient(cc).PluginBundles(ctx, &pb.PluginBundlesRequest{Have: have})
	if err != nil {
		return nil, fmt.Errorf("plugin bundles %s: %w", c.addr, err)
	}
	out := make([]core.PluginBundle, 0, len(resp.GetBundles()))
	for _, b := range resp.GetBundles() {
		out = append(out, core.PluginBundle{Name: b.GetName(), Source: b.GetSource(), SHA256: b.GetSha256(), Error: b.GetError()})
	}
	return out, nil
}

func (c *Client) current() grpc.BidiStreamingClient[pb.ConnectRequest, pb.ConnectResponse] {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stream
}

// Recv returns the next CP message.
func (c *Client) Recv(_ context.Context) (core.CPMessage, error) {
	s := c.current()
	if s == nil {
		return core.CPMessage{}, fmt.Errorf("recv: %w", core.ErrNotConnected)
	}
	r, err := s.Recv()
	if err != nil {
		return core.CPMessage{}, fmt.Errorf("recv: %w: %w", core.ErrNotConnected, err)
	}
	return fromPBResponse(r), nil
}

// Send sends a message to the CP.
func (c *Client) Send(_ context.Context, msg core.WorkerMessage) error {
	s := c.current()
	if s == nil {
		return fmt.Errorf("send: %w", core.ErrNotConnected)
	}
	req, err := toPBRequest(msg)
	if err != nil {
		return err
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if err := s.Send(req); err != nil {
		return fmt.Errorf("send: %w: %w", core.ErrNotConnected, err)
	}
	return nil
}

// Close closes the stream and the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	cc, cancel := c.cc, c.cancel
	c.cc, c.stream, c.cancel = nil, nil, nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cc != nil {
		if err := cc.Close(); err != nil {
			return fmt.Errorf("close: %w", err)
		}
	}
	return nil
}
