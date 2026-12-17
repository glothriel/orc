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

// HeartbeatTimeout is how long a worker may stay silent before the CP
// treats it as disconnected.
const HeartbeatTimeout = 30 * time.Second

// KeepaliveTime is the HTTP/2 ping period of the client, so a silently
// dead CP is noticed by the worker (the server permits pings this often).
const KeepaliveTime = 20 * time.Second

// queue is an unbounded queue of messages to one worker.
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
	pb.UnimplementedWorkerServiceServer
	addr    string
	workers []string
	lookup  TokenLookup
	clock   core.Clock
	logger  *slog.Logger
	mu      sync.Mutex
	handler core.WorkerHandler
	conns   map[string]*queue
	lis     net.Listener
	egress  core.EgressHandler
	bundles core.PluginBundleHandler
}

var _ core.WorkerServer = (*Server)(nil)

// TokenLookup returns the bearer token of a worker. It is called for every
// stream, so a token that cannot be resolved refuses the worker until it can.
type TokenLookup func(ctx context.Context, workerID string) (string, error)

// NewServer returns a server listening on addr; workers are the configured
// worker IDs and lookup returns the bearer token of one.
func NewServer(addr string, workers []string, lookup TokenLookup, clock core.Clock, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Server{addr: addr, workers: workers, lookup: lookup, clock: clock, logger: logger, conns: map[string]*queue{}}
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

// Serve accepts workers until ctx is done.
func (s *Server) Serve(ctx context.Context, h core.WorkerHandler) error {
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
	pb.RegisterWorkerServiceServer(gs, s)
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

// SendTo queues a message for a connected worker.
func (s *Server) SendTo(_ context.Context, workerID string, msg core.CPMessage) error {
	s.mu.Lock()
	q, ok := s.conns[workerID]
	s.mu.Unlock()
	if !ok || !q.push(msg) {
		return fmt.Errorf("send to %s: %w", workerID, core.ErrNotConnected)
	}
	return nil
}

// bearer returns the bearer token of the metadata if it belongs to a
// configured worker.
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
	if _, err := s.workerFor(ctx, token); err != nil {
		return "", err
	}
	return token, nil
}

// workerFor returns the worker whose token is token.
func (s *Server) workerFor(ctx context.Context, token string) (string, error) {
	for _, id := range s.workers {
		if s.owns(ctx, id, token) {
			return id, nil
		}
	}
	return "", status.Error(codes.Unauthenticated, "unknown token")
}

// owns reports whether token is the token of worker id.
// A token that does not resolve is owned by no one.
func (s *Server) owns(ctx context.Context, id, token string) bool {
	if !slices.Contains(s.workers, id) {
		return false
	}
	t, err := s.lookup(ctx, id)
	if err != nil {
		s.logger.Warn("worker token not resolved", "worker", id, "error", err)
		return false
	}
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1
}

var _ core.PluginBundleServer = (*Server)(nil)

// HandlePluginBundles sets the handler of WorkerService.PluginBundles.
// Without one the call answers Unavailable.
func (s *Server) HandlePluginBundles(h core.PluginBundleHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bundles = h
}

// PluginBundles answers an authenticated worker with the worker files of
// script plugins that differ from the hashes it holds.
func (s *Server) PluginBundles(ctx context.Context, req *pb.PluginBundlesRequest) (*pb.PluginBundlesResponse, error) {
	if _, err := s.workerOf(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	h := s.bundles
	s.mu.Unlock()
	if h == nil {
		return nil, status.Error(codes.Unavailable, "plugin bundles are not served")
	}
	bundles, err := h.PluginBundles(ctx, req.GetHave())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "plugin bundles: %v", err)
	}
	out := &pb.PluginBundlesResponse{}
	for _, b := range bundles {
		out.Bundles = append(out.Bundles, &pb.PluginBundle{Name: b.Name, Source: b.Source, Sha256: b.SHA256, Error: b.Error})
	}
	return out, nil
}

// Connect serves one worker stream.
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
	workerID := reg.GetWorkerId()
	if !s.owns(stream.Context(), workerID, token) {
		return status.Errorf(codes.PermissionDenied, "the token is not the token of worker %q", workerID)
	}
	s.mu.Lock()
	h := s.handler
	if h == nil {
		s.mu.Unlock()
		return status.Error(codes.Unavailable, "not serving")
	}
	old := s.conns[workerID]
	q := newQueue()
	s.conns[workerID] = q
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer s.drop(ctx, workerID, q, h)

	msg, _ := fromPBRequest(first)
	info := *msg.Register
	info.Connected = true
	if err := h.Connected(ctx, info); err != nil {
		return status.Errorf(codes.Internal, "connect: %v", err)
	}
	var lastSeen syncTime
	lastSeen.set(s.clock.Now())
	go s.send(ctx, cancel, stream, q)
	go s.watch(ctx, cancel, workerID, &lastSeen)
	go s.recv(ctx, cancel, stream, workerID, h, &lastSeen)
	// Returning ends the stream, which also unblocks a pending Recv.
	<-ctx.Done()
	if stream.Context().Err() != nil {
		return fmt.Errorf("worker %s: %w", workerID, stream.Context().Err())
	}
	return status.Error(codes.Unavailable, "worker stream closed (heartbeat timeout, replaced or receive error)")
}

// recv passes worker messages to the handler until the stream fails.
func (s *Server) recv(ctx context.Context, cancel context.CancelFunc, stream grpc.BidiStreamingServer[pb.ConnectRequest, pb.ConnectResponse], workerID string, h core.WorkerHandler, lastSeen *syncTime) {
	defer cancel()
	for {
		req, err := stream.Recv()
		if err != nil || ctx.Err() != nil {
			return
		}
		lastSeen.set(s.clock.Now())
		m, err := fromPBRequest(req)
		if err != nil {
			s.logger.Warn("bad worker message", "worker", workerID, "error", err)
			continue
		}
		if err := h.Message(ctx, workerID, m); err != nil {
			s.logger.Warn("worker message", "worker", workerID, "error", err)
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

// watch disconnects a worker silent for HeartbeatTimeout.
func (s *Server) watch(ctx context.Context, cancel context.CancelFunc, workerID string, last *syncTime) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.clock.After(HeartbeatTimeout / 3):
		}
		if s.clock.Now().Sub(last.get()) >= HeartbeatTimeout {
			s.logger.Warn("worker heartbeat timeout", "worker", workerID)
			cancel()
			return
		}
	}
}

func (s *Server) drop(ctx context.Context, workerID string, q *queue, h core.WorkerHandler) {
	q.close()
	s.mu.Lock()
	mine := s.conns[workerID] == q
	if mine {
		delete(s.conns, workerID)
	}
	s.mu.Unlock()
	if mine {
		h.Disconnected(context.WithoutCancel(ctx), workerID)
	}
}

type syncTime struct {
	mu sync.Mutex
	t  time.Time
}

func (s *syncTime) set(t time.Time) { s.mu.Lock(); s.t = t; s.mu.Unlock() }
func (s *syncTime) get() time.Time  { s.mu.Lock(); defer s.mu.Unlock(); return s.t }
