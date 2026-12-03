package inproc_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/transport/inproc"
)

type egressFunc func(ctx context.Context, edgeID, service string, req *http.Request) (*http.Response, error)

func (f egressFunc) Egress(ctx context.Context, edgeID, service string, req *http.Request) (*http.Response, error) {
	return f(ctx, edgeID, service, req)
}

func TestEgress(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	h := mocks.NewMockEdgeHandler(ctrl)
	h.EXPECT().Connected(gomock.Any(), gomock.Any()).Return(nil)
	h.EXPECT().Disconnected(gomock.Any(), "e1").AnyTimes()
	hub := inproc.NewHub()
	c := hub.Client()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("hi"))

	_, err := c.RoundTrip(ctx, "anthropic", req)
	require.ErrorIs(t, err, core.ErrNotConnected)

	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = hub.Serve(serveCtx, h) }()
	require.NoError(t, c.Connect(ctx, core.EdgeInfo{ID: "e1"}))
	defer func() { _ = c.Close() }()

	_, err = c.RoundTrip(ctx, "anthropic", req)
	require.ErrorContains(t, err, "not served")

	hub.HandleEgress(egressFunc(func(_ context.Context, edgeID, service string, r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString(edgeID + "/" + service + r.URL.Path + ":" + string(b))
		return rec.Result(), nil
	}))
	resp, err := c.RoundTrip(ctx, "anthropic", req)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	require.Equal(t, "e1/anthropic/v1/messages:hi", string(b))
}
