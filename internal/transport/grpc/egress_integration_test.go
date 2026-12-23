//go:build integration

package grpctransport_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// echoEgress answers with the request it got: method, path, query and
// headers in response headers, the body as the body.
type echoEgress struct{ workers chan string }

func (e echoEgress) Egress(_ context.Context, workerID, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	if proxy == "broken" {
		return nil, errors.New("no such proxy")
	}
	e.workers <- workerID
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Proxy", proxy)
	rec.Header().Set("X-Method", req.Method)
	rec.Header().Set("X-Path", req.URL.Path)
	rec.Header().Set("X-Host", req.URL.Host+"|"+req.Host)
	rec.Header().Set("X-Query", req.URL.RawQuery)
	rec.Header().Set("X-Access", fmt.Sprint(access))
	rec.Header()["X-Multi"] = req.Header["X-Multi"]
	rec.WriteHeader(http.StatusCreated)
	_, _ = rec.Write(body)
	return rec.Result(), nil
}

func connectedClient(t *testing.T, token string) (*grpctransport.EgressClient, echoEgress) {
	t.Helper()
	clock := sysmem.NewClock(time.Unix(0, 0))
	eg := echoEgress{workers: make(chan string, 10)}
	srv := newServer("127.0.0.1:0", tokens(), clock, nil)
	srv.HandleEgress(eg)
	addr, err := srv.Listen(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, newRecorder()) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	c := grpctransport.NewEgressClient(addr, token)
	t.Cleanup(func() { _ = c.Close() })
	return c, eg
}

func TestEgressRoundTrip(t *testing.T) {
	c, eg := connectedClient(t, "secret-2")
	ctx := context.Background()

	big := make([]byte, 3<<20) // many chunks each way
	_, _ = rand.Read(big)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ignored.invalid/org/repo.git/git-upload-pack?x=1&y=2", bytes.NewReader(big))
	require.NoError(t, err)
	req.Header.Add("X-Multi", "a")
	req.Header.Add("X-Multi", "b")
	access := core.JobGrant{Job: "i/n/1", Push: []core.PushRef{{Repo: "org/repo", Branch: "bot/1"}, {Repo: "org/repo", Tag: "v1"}}, Access: map[string]map[string]any{"git": {"read": []any{"a/b"}}, "other": {"x": "y"}}, Tools: true, Repos: []string{"org/repo"}}
	resp, err := c.RoundTrip(ctx, "git", access, req)
	require.NoError(t, err)
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, "e2", <-eg.workers, "the CP knows the worker from its token")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.Equal(t, "git", resp.Header.Get("X-Proxy"))
	require.Equal(t, http.MethodPost, resp.Header.Get("X-Method"))
	require.Equal(t, "/org/repo.git/git-upload-pack", resp.Header.Get("X-Path"))
	require.Equal(t, "x=1&y=2", resp.Header.Get("X-Query"))
	require.Equal(t, "ignored.invalid|ignored.invalid", resp.Header.Get("X-Host"), "the host reaches the CP")
	require.Equal(t, []string{"a", "b"}, resp.Header["X-Multi"])
	// the CP sees the job, the pushes, the repos and the called proxy's settings only
	seen := core.JobGrant{Job: access.Job, Push: access.Push, Access: map[string]map[string]any{"git": access.Access["git"]}, Repos: access.Repos}
	require.Equal(t, fmt.Sprint(seen), resp.Header.Get("X-Access"), "the access reaches the CP")
	require.True(t, bytes.Equal(big, got), "the body survives both ways")

	// no body
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "/info/refs", nil)
	require.NoError(t, err)
	resp, err = c.RoundTrip(ctx, "git", core.JobGrant{}, req)
	require.NoError(t, err)
	got, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Empty(t, got)
	<-eg.workers
}

func TestEgressHandlerError(t *testing.T) {
	c, _ := connectedClient(t, "secret-1")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/x", nil)
	require.NoError(t, err)
	_, err = c.RoundTrip(context.Background(), "broken", core.JobGrant{}, req)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "no such proxy"), err.Error())
}

func TestEgressNotConnected(t *testing.T) {
	c := grpctransport.NewEgressClient("127.0.0.1:1", "secret-1")
	defer func() { _ = c.Close() }()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/x", nil)
	require.NoError(t, err)
	_, err = c.RoundTrip(context.Background(), "git", core.JobGrant{}, req)
	require.ErrorIs(t, err, core.ErrNotConnected)
}

func TestEgressWrongToken(t *testing.T) {
	clock := sysmem.NewClock(time.Unix(0, 0))
	srv := newServer("127.0.0.1:0", tokens(), clock, nil)
	srv.HandleEgress(echoEgress{workers: make(chan string, 10)})
	addr, err := srv.Listen(context.Background())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, newRecorder()) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	for _, auth := range []string{"", "Bearer nope"} {
		cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		sctx := context.Background()
		if auth != "" {
			sctx = metadata.AppendToOutgoingContext(sctx, "authorization", auth)
		}
		s, err := pb.NewEgressServiceClient(cc).Forward(sctx)
		require.NoError(t, err)
		_, err = s.Recv()
		require.Equal(t, codes.Unauthenticated, status.Code(err), auth)
		_ = cc.Close()
	}
}

func TestEgressToolRoundTrip(t *testing.T) {
	c, _ := connectedClient(t, "secret-2")
	req, err := http.NewRequest(http.MethodGet, "http://ignored.invalid/x", http.NoBody)
	require.NoError(t, err)
	_, err = c.ToolRoundTrip(context.Background(), "jira", req)
	require.ErrorIs(t, err, core.ErrNoToolCall, "a tool request needs a tool call")

	ctx := core.WithToolCall(context.Background(), core.ToolCall{Job: "i/n/1", Tool: "jira.read", Params: []byte(`{"project":"A"}`)})
	resp, err := c.ToolRoundTrip(ctx, "jira", req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, "{i/n/1 jira.read [] map[jira:map[project:A]] false []}", resp.Header.Get("X-Access"))
}
