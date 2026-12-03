package inproc_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/transport/inproc"
)

type egressFunc func(ctx context.Context, edgeID, service string, access core.SandboxAccess, req *http.Request) (*http.Response, error)

func (f egressFunc) Egress(ctx context.Context, edgeID, service string, access core.SandboxAccess, req *http.Request) (*http.Response, error) {
	return f(ctx, edgeID, service, access, req)
}

func TestEgress(t *testing.T) {
	ctx := context.Background()
	hub := inproc.NewHub()
	c := hub.Egress("e1")
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("hi"))

	_, err := c.RoundTrip(ctx, "anthropic", core.SandboxAccess{}, req)
	require.ErrorIs(t, err, core.ErrNotConnected)

	hub.HandleEgress(egressFunc(func(_ context.Context, edgeID, service string, access core.SandboxAccess, r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString(edgeID + "/" + access.Job + "/" + service + r.URL.Path + ":" + string(b))
		return rec.Result(), nil
	}))
	resp, err := c.RoundTrip(ctx, "anthropic", core.SandboxAccess{Job: "j"}, req)
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	require.Equal(t, "e1/j/anthropic/v1/messages:hi", string(b))
}
