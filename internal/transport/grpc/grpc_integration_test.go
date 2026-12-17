//go:build integration

package grpctransport_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"orc/internal/core"
	sysmem "orc/internal/sys/memory"
	grpctransport "orc/internal/transport/grpc"
	pb "orc/internal/transport/grpc/orcv1"
)

// recorder is a core.WorkerHandler that reports every call on channels.
type recorder struct {
	connected    chan core.WorkerInfo
	msgs         chan core.WorkerMessage
	disconnected chan string
	onConnect    func(ctx context.Context, info core.WorkerInfo) error
}

func newRecorder() *recorder {
	return &recorder{connected: make(chan core.WorkerInfo, 10), msgs: make(chan core.WorkerMessage, 10), disconnected: make(chan string, 10)}
}

func (r *recorder) Connected(ctx context.Context, info core.WorkerInfo) error {
	r.connected <- info
	if r.onConnect != nil {
		return r.onConnect(ctx, info)
	}
	return nil
}

func (r *recorder) Message(_ context.Context, _ string, msg core.WorkerMessage) error {
	r.msgs <- msg
	return nil
}

func (r *recorder) Disconnected(_ context.Context, workerID string) { r.disconnected <- workerID }

func tokens() map[string]string { return map[string]string{"e1": "secret-1", "e2": "secret-2"} }

// newServer is NewServer over a fixed token map.
func newServer(addr string, m map[string]string, clock core.Clock, logger *slog.Logger) *grpctransport.Server {
	var ids []string
	for id := range m {
		ids = append(ids, id)
	}
	return grpctransport.NewServer(addr, ids, func(_ context.Context, id string) (string, error) { return m[id], nil }, clock, logger)
}

// serve starts a server on a free loopback port and returns its address.
func serve(t *testing.T, clock core.Clock, h core.WorkerHandler) (*grpctransport.Server, string) {
	t.Helper()
	srv := newServer("127.0.0.1:0", tokens(), clock, nil)
	addr, err := srv.Listen(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, h) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	return srv, addr
}

// rawStream opens a stream with a raw authorization header.
func rawStream(t *testing.T, addr, auth string) grpc.BidiStreamingClient[pb.ConnectRequest, pb.ConnectResponse] {
	t.Helper()
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = cc.Close() })
	ctx := context.Background()
	if auth != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", auth)
	}
	s, err := pb.NewWorkerServiceClient(cc).Connect(ctx)
	require.NoError(t, err)
	return s
}

func TestAuthentication(t *testing.T) {
	register := func(id string) *pb.ConnectRequest {
		return &pb.ConnectRequest{Msg: &pb.ConnectRequest_Register{Register: &pb.Register{WorkerId: id}}}
	}
	accepted := &pb.ConnectRequest{Msg: &pb.ConnectRequest_Accepted{Accepted: &pb.Accepted{JobId: "j"}}}
	tests := []struct {
		name  string
		auth  string
		first *pb.ConnectRequest
		code  codes.Code
	}{
		{"no token", "", register("e1"), codes.Unauthenticated},
		{"not bearer", "Basic secret-1", register("e1"), codes.Unauthenticated},
		{"unknown token", "Bearer nope", register("e1"), codes.Unauthenticated},
		{"token of another worker", "Bearer secret-1", register("e2"), codes.PermissionDenied},
		{"unknown worker", "Bearer secret-1", register("e3"), codes.PermissionDenied},
		{"first message not register", "Bearer secret-1", accepted, codes.InvalidArgument},
	}
	rec := newRecorder()
	_, addr := serve(t, sysmem.NewClock(time.Unix(0, 0)), rec)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := rawStream(t, addr, tt.auth)
			_ = s.Send(tt.first) // may fail once the server rejected the stream
			_, err := s.Recv()
			require.Equal(t, tt.code, status.Code(err), "%v", err)
		})
	}
	require.Empty(t, rec.connected)

	c := grpctransport.NewClient(addr, "secret-2")
	require.NoError(t, c.Connect(context.Background(), core.WorkerInfo{ID: "e2", Repos: []string{"org/api"}, Proxies: []string{"git"}, Images: []string{"default", "big"}}))
	defer func() { require.NoError(t, c.Close()) }()
	info := <-rec.connected
	require.Equal(t, core.WorkerInfo{ID: "e2", Repos: []string{"org/api"}, Proxies: []string{"git"}, Images: []string{"default", "big"}, Connected: true}, info)
}

func TestMessagesBothWays(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder()
	clock := sysmem.NewClock(time.Unix(0, 0))
	srv, addr := serve(t, clock, rec)
	job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Kind: "shell", Worker: "e1", Params: json.RawMessage(`{"cmd":"true"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b", From: "main", Manifest: "base: x"}}}, CreatedAt: time.Unix(5, 0).UTC()}
	rec.onConnect = func(ctx context.Context, info core.WorkerInfo) error {
		return srv.SendTo(ctx, info.ID, core.CPMessage{Job: &job})
	}
	require.ErrorIs(t, srv.SendTo(ctx, "e1", core.CPMessage{Cancel: "x"}), core.ErrNotConnected)

	c := grpctransport.NewClient(addr, "secret-1")
	_, err := c.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
	require.ErrorIs(t, c.Send(ctx, core.WorkerMessage{Accepted: "j"}), core.ErrNotConnected)
	require.NoError(t, c.Connect(ctx, core.WorkerInfo{ID: "e1", Version: "v", Agents: []string{"claude"}, ActiveJobs: 1}))
	<-rec.connected
	m, err := c.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, job, *m.Job)
	require.NoError(t, srv.SendTo(ctx, "e1", core.CPMessage{Cancel: job.ID}))
	m, err = c.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, core.CPMessage{Cancel: job.ID}, m)
	reply := core.FeedbackReply{RequestID: "r1", Message: "sent", Error: "nope"}
	require.NoError(t, srv.SendTo(ctx, "e1", core.CPMessage{FeedbackReply: &reply}))
	m, err = c.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, core.CPMessage{FeedbackReply: &reply}, m)

	at := time.Unix(7, 0).UTC()
	sent := []core.WorkerMessage{
		{Accepted: job.ID},
		{Event: &core.JobEvent{JobID: job.ID, Seq: 1, Kind: "shell_output", Data: json.RawMessage(`{"line":"x"}`), At: at}},
		{Result: &core.JobMessageResult{JobID: job.ID, Result: core.JobResult{Status: core.JobOK, Port: "pass", Output: map[string]any{"exit_code": 0.0}}}},
		{Result: &core.JobMessageResult{JobID: job.ID, Result: core.JobResult{Status: core.JobError, Error: "boom"}}},
		{Heartbeat: &core.Heartbeat{ActiveJobs: 2}},
		{Feedback: &core.Feedback{RequestID: "r1", JobID: "chat/c/1", Text: "add X"}},
	}
	for _, msg := range sent {
		require.NoError(t, c.Send(ctx, msg))
		require.Equal(t, msg, <-rec.msgs)
	}
	require.Error(t, c.Send(ctx, core.WorkerMessage{}))
	require.Error(t, c.Send(ctx, core.WorkerMessage{Result: &core.JobMessageResult{Result: core.JobResult{Output: map[string]any{"f": func() {}}}}}))

	require.NoError(t, c.Close())
	require.Equal(t, "e1", <-rec.disconnected)
	_, err = c.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
}

// TestHeartbeatTimeout: a worker silent for 30 s is disconnected by the CP;
// any message (heartbeat or other) keeps it alive.
func TestHeartbeatTimeout(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder()
	clock := sysmem.NewClock(time.Unix(0, 0))
	srv, addr := serve(t, clock, rec)
	c := grpctransport.NewClient(addr, "secret-1")
	require.NoError(t, c.Connect(ctx, core.WorkerInfo{ID: "e1"}))
	defer func() { _ = c.Close() }()
	<-rec.connected

	clock.BlockUntil(1)
	clock.Advance(20 * time.Second) // two watch periods without a message
	clock.BlockUntil(1)
	require.NoError(t, c.Send(ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{}}))
	<-rec.msgs
	clock.Advance(20 * time.Second) // 20 s since the heartbeat: still alive
	clock.BlockUntil(1)
	require.Empty(t, rec.disconnected)
	require.NoError(t, srv.SendTo(ctx, "e1", core.CPMessage{Cancel: "still-here"}))
	m, err := c.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, "still-here", m.Cancel)

	clock.Advance(10 * time.Second) // 30 s of silence
	require.Equal(t, "e1", <-rec.disconnected)
	_, err = c.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
	require.ErrorIs(t, srv.SendTo(ctx, "e1", core.CPMessage{Cancel: "x"}), core.ErrNotConnected)
}

// TestReplacedConnection: a second connection of the same worker replaces
// the first one without a Disconnected call.
func TestReplacedConnection(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder()
	srv, addr := serve(t, sysmem.NewClock(time.Unix(0, 0)), rec)
	first := grpctransport.NewClient(addr, "secret-1")
	require.NoError(t, first.Connect(ctx, core.WorkerInfo{ID: "e1"}))
	<-rec.connected
	second := grpctransport.NewClient(addr, "secret-1")
	require.NoError(t, second.Connect(ctx, core.WorkerInfo{ID: "e1"}))
	defer func() { require.NoError(t, second.Close()) }()
	<-rec.connected
	_, err := first.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
	require.NoError(t, first.Close())
	require.NoError(t, srv.SendTo(ctx, "e1", core.CPMessage{Cancel: "c"}))
	m, err := second.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, "c", m.Cancel)
	require.Empty(t, rec.disconnected)
}

func TestServeErrors(t *testing.T) {
	srv := newServer("256.0.0.1:1", tokens(), sysmem.NewClock(time.Unix(0, 0)), nil)
	require.Error(t, srv.Serve(context.Background(), newRecorder()))

}

type bundleHandler func(have map[string]string) []core.PluginBundle

func (f bundleHandler) PluginBundles(_ context.Context, have map[string]string) ([]core.PluginBundle, error) {
	return f(have), nil
}

func TestPluginBundles(t *testing.T) {
	ctx := context.Background()
	srv, addr := serve(t, sysmem.NewClock(time.Unix(0, 0)), newRecorder())
	c := grpctransport.NewClient(addr, "secret-1")
	_, err := c.PluginBundles(ctx, map[string]string{"loki": ""})
	require.Equal(t, codes.Unavailable, status.Code(errors.Unwrap(err)), "no handler: %v", err)

	srv.HandlePluginBundles(bundleHandler(func(have map[string]string) []core.PluginBundle {
		switch have["loki"] {
		case "":
			return []core.PluginBundle{{Name: "loki", Source: "export const a = 1;", SHA256: "h1"}, {Name: "gone", Error: "no worker file"}}
		default:
			return nil
		}
	}))
	got, err := c.PluginBundles(ctx, map[string]string{"loki": "", "gone": ""})
	require.NoError(t, err)
	require.Equal(t, []core.PluginBundle{{Name: "loki", Source: "export const a = 1;", SHA256: "h1"}, {Name: "gone", Error: "no worker file"}}, got)
	got, err = c.PluginBundles(ctx, map[string]string{"loki": "h1"})
	require.NoError(t, err)
	require.Empty(t, got)

	_, err = grpctransport.NewClient(addr, "wrong").PluginBundles(ctx, nil)
	require.Equal(t, codes.Unauthenticated, status.Code(errors.Unwrap(err)))
}
