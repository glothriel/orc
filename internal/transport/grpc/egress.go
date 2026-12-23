package grpctransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"orc/internal/core"
	pb "orc/internal/transport/grpc/orcv1"
)

// egressChunk is the largest body chunk of one message (well under the
// 4 MiB gRPC message limit).
const egressChunk = 32 << 10

var (
	_ core.EgressServer = (*Server)(nil)
	_ core.EgressTunnel = (*EgressClient)(nil)
)

// HandleEgress sets the handler of EgressService.Forward. Without one the
// service answers Unavailable.
func (s *Server) HandleEgress(h core.EgressHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.egress = h
}

// egressService serves EgressService for a Server.
type egressService struct {
	pb.UnimplementedEgressServiceServer
	s *Server
}

// workerOf returns the worker whose token the stream carries.
func (s *Server) workerOf(ctx context.Context) (string, error) {
	token, err := s.bearer(ctx)
	if err != nil {
		return "", err
	}
	return s.workerFor(ctx, token)
}

// Forward serves one HTTP exchange of a worker.
func (e egressService) Forward(stream grpc.BidiStreamingServer[pb.ForwardRequest, pb.ForwardResponse]) error {
	workerID, err := e.s.workerOf(stream.Context())
	if err != nil {
		return err
	}
	e.s.mu.Lock()
	h := e.s.egress
	e.s.mu.Unlock()
	if h == nil {
		return status.Error(codes.Unavailable, "egress is not served")
	}
	first, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("egress head: %w", err)
	}
	head := first.GetHead()
	if head == nil {
		return status.Error(codes.InvalidArgument, "the first message must be RequestHead")
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, head.GetMethod(), (&url.URL{Host: head.GetHost(), Path: head.GetPath(), RawQuery: head.GetRawQuery()}).String(), &frameReader{next: func() ([]byte, error) {
		m, err := stream.Recv()
		if err != nil {
			return nil, err //nolint:wrapcheck // io.EOF must reach the reader as is
		}
		return m.GetBody(), nil
	}})
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "egress request: %v", err)
	}
	req.Header = fromPBHeaders(head.GetHeaders())
	req.ContentLength = head.GetContentLength()
	access := core.JobGrant{Job: head.GetJob(), Repos: head.GetRepos()}
	for _, p := range head.GetPush() {
		ref := core.PushRef{Repo: p.GetRepo(), Branch: p.GetBranch(), Tag: p.GetTag()}
		if !ref.Valid() {
			return status.Errorf(codes.InvalidArgument, "egress push entry %q: needs a repo and exactly one of branch and tag", p.GetRepo())
		}
		access.Push = append(access.Push, ref)
	}
	access.Tool = head.GetTool()
	if raw := head.GetSettings(); len(raw) > 0 || access.Tool != "" {
		settings := map[string]any{}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &settings); err != nil {
				return status.Errorf(codes.InvalidArgument, "egress settings: %v", err)
			}
		}
		access.Access = map[string]map[string]any{head.GetProxy(): settings}
	}
	resp, err := h.Egress(ctx, workerID, head.GetProxy(), access, req)
	if err != nil {
		return status.Errorf(codes.Unavailable, "egress %s: %v", head.GetProxy(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := stream.Send(&pb.ForwardResponse{Msg: &pb.ForwardResponse_Head{Head: &pb.ResponseHead{Status: int32(resp.StatusCode), Headers: toPBHeaders(resp.Header)}}}); err != nil { //nolint:gosec // HTTP status codes fit
		return fmt.Errorf("egress response head: %w", err)
	}
	return sendChunks(resp.Body, func(b []byte) error {
		return stream.Send(&pb.ForwardResponse{Msg: &pb.ForwardResponse_Body{Body: b}})
	})
}

// EgressClient is the worker side of egress: its own connection to the CP,
// independent of the worker's job stream (a process that only needs egress
// does not register as a worker).
type EgressClient struct {
	addr  string
	token string
	mu    sync.Mutex
	cc    *grpc.ClientConn
}

// NewEgressClient returns an egress client of the CP at addr
// authenticating with a worker's token. It dials on first use.
func NewEgressClient(addr, token string) *EgressClient {
	return &EgressClient{addr: addr, token: token}
}

func (c *EgressClient) conn() (*grpc.ClientConn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cc == nil {
		cc, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: KeepaliveTime, Timeout: HeartbeatTimeout / 3}))
		if err != nil {
			return nil, fmt.Errorf("egress: dial %s: %w", c.addr, err)
		}
		c.cc = cc
	}
	return c.cc, nil
}

// Close closes the connection.
func (c *EgressClient) Close() error {
	c.mu.Lock()
	cc := c.cc
	c.cc = nil
	c.mu.Unlock()
	if cc != nil {
		if err := cc.Close(); err != nil {
			return fmt.Errorf("egress close: %w", err)
		}
	}
	return nil
}

// RoundTrip carries one HTTP exchange to the CP.
func (c *EgressClient) RoundTrip(ctx context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	return c.roundTrip(ctx, proxy, access, req)
}

// ToolRoundTrip carries the request of the tool call in ctx to the CP.
func (c *EgressClient) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	tc, ok := core.ToolCallFrom(ctx)
	if !ok {
		return nil, fmt.Errorf("egress %s: %w", proxy, core.ErrNoToolCall)
	}
	return c.roundTrip(ctx, proxy, core.JobGrant{Job: tc.Job, Tool: tc.Tool}, req, tc.Params...)
}

func (c *EgressClient) roundTrip(ctx context.Context, proxy string, access core.JobGrant, req *http.Request, toolParams ...byte) (*http.Response, error) {
	cc, err := c.conn()
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token))
	stream, err := pb.NewEgressServiceClient(cc).Forward(sctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("egress: %w: %w", core.ErrNotConnected, err)
	}
	length := req.ContentLength
	if req.Body == nil || req.Body == http.NoBody {
		length = 0
	} else if length == 0 {
		length = -1
	}
	head := &pb.RequestHead{Proxy: proxy, Method: req.Method, Path: req.URL.Path, RawQuery: req.URL.RawQuery, Headers: toPBHeaders(req.Header), ContentLength: length, Job: access.Job, Tool: access.Tool, Repos: access.Repos, Host: req.URL.Host}
	if access.Tool != "" {
		head.Settings = toolParams
	} else if settings, ok := access.Access[proxy]; ok {
		raw, err := json.Marshal(settings)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("egress settings: %w", err)
		}
		head.Settings = raw
	}
	for _, p := range access.Push {
		head.Push = append(head.Push, &pb.PushRef{Repo: p.Repo, Branch: p.Branch, Tag: p.Tag})
	}
	if err := stream.Send(&pb.ForwardRequest{Msg: &pb.ForwardRequest_Head{Head: head}}); err != nil {
		cancel()
		return nil, fmt.Errorf("egress: %w", err)
	}
	// The body goes up while the response may already come down (git
	// sends its whole pack before reading, but nothing requires that).
	go func() {
		if req.Body != nil {
			err := sendChunks(req.Body, func(b []byte) error {
				return stream.Send(&pb.ForwardRequest{Msg: &pb.ForwardRequest_Body{Body: b}})
			})
			_ = req.Body.Close()
			if err != nil {
				cancel()
				return
			}
		}
		_ = stream.CloseSend()
	}()
	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("egress %s: %w", proxy, err)
	}
	rh := first.GetHead()
	if rh == nil {
		cancel()
		return nil, fmt.Errorf("egress %s: the first response message is not ResponseHead", proxy)
	}
	body := &frameReader{next: func() ([]byte, error) {
		m, err := stream.Recv()
		if err != nil {
			return nil, err //nolint:wrapcheck // io.EOF must reach the reader as is
		}
		return m.GetBody(), nil
	}, close: cancel}
	return &http.Response{
		Status: fmt.Sprintf("%d %s", rh.GetStatus(), http.StatusText(int(rh.GetStatus()))), StatusCode: int(rh.GetStatus()),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: fromPBHeaders(rh.GetHeaders()), Body: body, ContentLength: -1, Request: req,
	}, nil
}

// frameReader reads a body from successive messages; next returns io.EOF
// at its end.
type frameReader struct {
	next  func() ([]byte, error)
	buf   []byte
	err   error
	close func()
}

func (r *frameReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		b, err := r.next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				err = fmt.Errorf("egress body: %w", err)
			}
			r.err = err
			continue
		}
		r.buf = b
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *frameReader) Close() error {
	if r.close != nil {
		r.close()
	}
	return nil
}

// sendChunks sends r in chunks of at most egressChunk bytes.
func sendChunks(r io.Reader, send func([]byte) error) error {
	buf := make([]byte, egressChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if serr := send(append([]byte(nil), buf[:n]...)); serr != nil {
				return fmt.Errorf("egress send: %w", serr)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("egress read: %w", err)
		}
	}
}

func toPBHeaders(h http.Header) []*pb.Header {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]*pb.Header, 0, len(names))
	for _, k := range names {
		out = append(out, &pb.Header{Name: k, Values: h[k]})
	}
	return out
}

func fromPBHeaders(hs []*pb.Header) http.Header {
	h := http.Header{}
	for _, x := range hs {
		for _, v := range x.GetValues() {
			h.Add(x.GetName(), v)
		}
	}
	return h
}
