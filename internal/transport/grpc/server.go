package grpctransport

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"orc/internal/core"
	pb "orc/internal/transport/grpc/orcv1"
)

// HeartbeatTimeout is how long an edge may stay silent before the CP
// treats it as disconnected.
const HeartbeatTimeout = 30 * time.Second

// KeepaliveTime is the HTTP/2 ping period of the client, so a silently
// dead CP is noticed by the edge (the server permits pings this often).
const KeepaliveTime = 20 * time.Second

// queue is an unbounded queue of messages to one edge.
type queue struct {
	mu     sync.Mutex
	items  []core.CPMessage
	wake   chan struct{}
	closed bool
}

func newQueue() *queue { return &queue{wake: make(chan struct{})} }

func (q *queue) push(m core.CPMessage) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.items = append(q.items, m)
	close(q.wake)
	q.wake = make(chan struct{})
	return true
}

func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		close(q.wake)
	}
}

func (q *queue) pop(ctx context.Context) (core.CPMessage, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			m := q.items[0]
			q.items = q.items[1:]
			q.mu.Unlock()
			return m, true
		}
		if q.closed {
			q.mu.Unlock()
			return core.CPMessage{}, false
		}
		wake := q.wake
		q.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return core.CPMessage{}, false
		}
	}
}

// Server is the CP side of the gRPC transport.
type Server struct {
	pb.UnimplementedEdgeServiceServer
	addr    string
	edges   []string
	lookup  TokenLookup
	clock   core.Clock
	logger  *slog.Logger
	mu      sync.Mutex
	handler core.EdgeHandler
	conns   map[string]*queue
	lis     net.Listener
	egress  core.EgressHandler
}

var _ core.EdgeServer = (*Server)(nil)

// TokenLookup returns the bearer token of an edge. It is called for every
// stream, so a token that cannot be resolved refuses the edge until it can.
type TokenLookup func(ctx context.Context, edgeID string) (string, error)

// NewServer returns a server listening on addr; edges are the configured
// edge IDs and lookup returns the bearer token of one.
func NewServer(addr string, edges []string, lookup TokenLookup, clock core.Clock, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Server{addr: addr, edges: edges, lookup: lookup, clock: clock, logger: logger, conns: map[string]*queue{}}
}

// Listen binds the address (optional; Serve binds when needed). It returns
// the bound address.
func (s *Server) Listen(ctx context.Context) (string, error) {
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return "", fmt.Errorf("grpc listen: %w", err)
	}
	s.mu.Lock()
	s.lis = lis
	s.mu.Unlock()
	return lis.Addr().String(), nil
}

// Serve accepts edges until ctx is done.
func (s *Server) Serve(ctx context.Context, h core.EdgeHandler) error {
	s.mu.Lock()
	lis := s.lis
	s.lis = nil
	s.mu.Unlock()
	if lis == nil {
		if _, err := s.Listen(ctx); err != nil {
			return err
		}
		s.mu.Lock()
		lis, s.lis = s.lis, nil
		s.mu.Unlock()
	}
	gs := grpc.NewServer(grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: KeepaliveTime / 2, PermitWithoutStream: true}))
	pb.RegisterEdgeServiceServer(gs, s)
	pb.RegisterEgressServiceServer(gs, egressService{s: s})
	s.mu.Lock()
	s.handler = h
	s.mu.Unlock()
	errc := make(chan error, 1)
	go func() { errc <- gs.Serve(lis) }()
	select {
	case <-ctx.Done():
		gs.Stop()
		<-errc
		s.mu.Lock()
		s.handler = nil
		s.mu.Unlock()
		return nil
	case err := <-errc:
		return fmt.Errorf("grpc serve: %w", err)
	}
}

// SendTo queues a message for a connected edge.
func (s *Server) SendTo(_ context.Context, edgeID string, msg core.CPMessage) error {
	s.mu.Lock()
	q, ok := s.conns[edgeID]
	s.mu.Unlock()
	if !ok || !q.push(msg) {
		return fmt.Errorf("send to %s: %w", edgeID, core.ErrNotConnected)
	}
	return nil
}

// bearer returns the bearer token of the metadata if it belongs to a
// configured edge.
func (s *Server) bearer(ctx context.Context) (string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) == 0 {
		return "", status.Error(codes.Unauthenticated, "missing bearer token")
	}
	token, ok := strings.CutPrefix(vals[0], "Bearer ")
	if !ok || token == "" {
		return "", status.Error(codes.Unauthenticated, "missing bearer token")
	}
	if _, err := s.edgeFor(ctx, token); err != nil {
		return "", err
	}
	return token, nil
}

// edgeFor returns the edge whose token is token.
func (s *Server) edgeFor(ctx context.Context, token string) (string, error) {
	for _, id := range s.edges {
		if s.owns(ctx, id, token) {
			return id, nil
		}
	}
	return "", status.Error(codes.Unauthenticated, "unknown token")
}

// owns reports whether token is the token of edge id.
// A token that does not resolve is owned by no one.
func (s *Server) owns(ctx context.Context, id, token string) bool {
	if !slices.Contains(s.edges, id) {
		return false
	}
	t, err := s.lookup(ctx, id)
	if err != nil {
		s.logger.Warn("edge token not resolved", "edge", id, "error", err)
		return false
	}
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1
}

// Connect serves one edge stream.
func (s *Server) Connect(stream grpc.BidiStreamingServer[pb.ConnectRequest, pb.ConnectResponse]) error {
	token, err := s.bearer(stream.Context())
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	reg := first.GetRegister()
	if reg == nil {
		return status.Error(codes.InvalidArgument, "the first message must be Register")
	}
	edgeID := reg.GetEdgeId()
	if !s.owns(stream.Context(), edgeID, token) {
		return status.Errorf(codes.PermissionDenied, "the token is not the token of edge %q", edgeID)
	}
	s.mu.Lock()
	h := s.handler
	if h == nil {
		s.mu.Unlock()
		return status.Error(codes.Unavailable, "not serving")
	}
	old := s.conns[edgeID]
	q := newQueue()
	s.conns[edgeID] = q
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer s.drop(ctx, edgeID, q, h)

	msg, _ := fromPBRequest(first)
	info := *msg.Register
	info.Connected = true
	if err := h.Connected(ctx, info); err != nil {
		return status.Errorf(codes.Internal, "connect: %v", err)
	}
	var lastSeen syncTime
	lastSeen.set(s.clock.Now())
	go s.send(ctx, cancel, stream, q)
	go s.watch(ctx, cancel, edgeID, &lastSeen)
	go s.recv(ctx, cancel, stream, edgeID, h, &lastSeen)
	// Returning ends the stream, which also unblocks a pending Recv.
	<-ctx.Done()
	if stream.Context().Err() != nil {
		return fmt.Errorf("edge %s: %w", edgeID, stream.Context().Err())
	}
	return status.Error(codes.Unavailable, "edge stream closed (heartbeat timeout, replaced or receive error)")
}

// recv passes edge messages to the handler until the stream fails.
func (s *Server) recv(ctx context.Context, cancel context.CancelFunc, stream grpc.BidiStreamingServer[pb.ConnectRequest, pb.ConnectResponse], edgeID string, h core.EdgeHandler, lastSeen *syncTime) {
	defer cancel()
	for {
		req, err := stream.Recv()
		if err != nil || ctx.Err() != nil {
			return
		}
		lastSeen.set(s.clock.Now())
		m, err := fromPBRequest(req)
		if err != nil {
			s.logger.Warn("bad edge message", "edge", edgeID, "error", err)
			continue
		}
		if err := h.Message(ctx, edgeID, m); err != nil {
			s.logger.Warn("edge message", "edge", edgeID, "error", err)
		}
	}
}

func (s *Server) send(ctx context.Context, cancel context.CancelFunc, stream grpc.BidiStreamingServer[pb.ConnectRequest, pb.ConnectResponse], q *queue) {
	defer cancel()
	for {
		m, ok := q.pop(ctx)
		if !ok {
			return
		}
		r, err := toPBResponse(m)
		if err != nil {
			continue
		}
		if err := stream.Send(r); err != nil {
			return
		}
	}
}

// watch disconnects an edge silent for HeartbeatTimeout.
func (s *Server) watch(ctx context.Context, cancel context.CancelFunc, edgeID string, last *syncTime) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.clock.After(HeartbeatTimeout / 3):
		}
		if s.clock.Now().Sub(last.get()) >= HeartbeatTimeout {
			s.logger.Warn("edge heartbeat timeout", "edge", edgeID)
			cancel()
			return
		}
	}
}

func (s *Server) drop(ctx context.Context, edgeID string, q *queue, h core.EdgeHandler) {
	q.close()
	s.mu.Lock()
	mine := s.conns[edgeID] == q
	if mine {
		delete(s.conns, edgeID)
	}
	s.mu.Unlock()
	if mine {
		h.Disconnected(context.WithoutCancel(ctx), edgeID)
	}
}

type syncTime struct {
	mu sync.Mutex
	t  time.Time
}

func (s *syncTime) set(t time.Time) { s.mu.Lock(); s.t = t; s.mu.Unlock() }
func (s *syncTime) get() time.Time  { s.mu.Lock(); defer s.mu.Unlock(); return s.t }
