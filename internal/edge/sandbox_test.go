package edge_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/edge"
)

// loopSandbox is a sandbox whose inside is the host's loopback.
type loopSandbox struct {
	mu        sync.Mutex
	spec      core.SandboxSpec
	listeners []net.Listener
	env       map[string]string
	destroyed bool
}

func (d *loopSandbox) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	d.spec = spec
	return d, nil
}

func (d *loopSandbox) Listen(string) (net.Listener, string, error) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	d.mu.Lock()
	d.listeners = append(d.listeners, lis)
	d.mu.Unlock()
	return lis, lis.Addr().String(), nil
}

func (d *loopSandbox) Exec(_ context.Context, spec core.SandboxExec) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.env = spec.Env
	return 7, nil
}

func (d *loopSandbox) Destroy(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.destroyed = true
	return nil
}

// recordingTunnel answers with what it got and keeps the request.
type recordingTunnel struct {
	got chan *http.Request
}

func (t recordingTunnel) RoundTrip(_ context.Context, service string, req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	t.got <- req
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	rec.WriteHeader(http.StatusAccepted)
	_, _ = rec.WriteString(service + ":" + string(b))
	return rec.Result(), nil
}

func TestSandboxGateway(t *testing.T) {
	ctx := context.Background()
	drv := &loopSandbox{}
	tun := recordingTunnel{got: make(chan *http.Request, 10)}
	egress := edge.EgressDriver{Driver: drv, Tunnel: tun, Services: []string{"anthropic", "openai", "git"}}
	_, err := egress.Create(ctx, core.SandboxSpec{ID: "sb0", Services: []string{"git"}})
	require.ErrorContains(t, err, "egress service")
	sb, err := egress.Create(ctx, core.SandboxSpec{ID: "sb1", Services: []string{"orc"}})
	require.NoError(t, err)
	require.Equal(t, core.SandboxSpec{ID: "sb1", Services: []string{"anthropic", "openai", "git", "orc"}}, drv.spec)
	_, _, err = sb.Listen("git")
	require.ErrorContains(t, err, "egress gateway")
	_, _, err = sb.Listen("orc")
	require.NoError(t, err)

	// the egress environment is under the command's own
	code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"x"}, Env: map[string]string{"OPENAI_API_KEY": "mine", "X": "1"}})
	require.NoError(t, err)
	require.Equal(t, 7, code)
	require.Equal(t, "mine", drv.env["OPENAI_API_KEY"])
	require.Equal(t, "1", drv.env["X"])
	_, err = sb.Exec(ctx, core.SandboxExec{Args: []string{"x"}})
	require.NoError(t, err)
	env := drv.env

	token := env["ANTHROPIC_API_KEY"]
	require.Len(t, token, 64)
	require.Equal(t, token, env["OPENAI_API_KEY"])
	require.Equal(t, env["ORC_EGRESS_ANTHROPIC"], env["ANTHROPIC_BASE_URL"])
	require.Equal(t, env["ORC_EGRESS_OPENAI"]+"/v1", env["OPENAI_BASE_URL"])
	require.Equal(t, "https://github.com/", env["GIT_CONFIG_VALUE_0"])
	gitBase := strings.TrimPrefix(env["ORC_EGRESS_GIT"], "http://")
	require.Equal(t, "url.http://orc:"+token+"@"+gitBase+"/.insteadOf", env["GIT_CONFIG_KEY_0"])

	do := func(base, path string, hdr map[string]string) (*http.Response, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, strings.NewReader("body"))
		require.NoError(t, err)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	// no token, wrong token: 401, nothing reaches the tunnel
	for _, hdr := range []map[string]string{nil, {"X-Api-Key": "nope"}, {"Authorization": "Bearer nope"}} {
		resp, _ := do(env["ANTHROPIC_BASE_URL"], "/v1/messages", hdr)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		require.Equal(t, `Basic realm="orc"`, resp.Header.Get("WWW-Authenticate"))
	}
	require.Empty(t, tun.got)

	// the API key header (anthropic)
	resp, body := do(env["ANTHROPIC_BASE_URL"], "/v1/messages?beta=true", map[string]string{"X-Api-Key": token, "Anthropic-Version": "2023-06-01"})
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	require.Equal(t, "anthropic:body", body)
	r := <-tun.got
	require.Equal(t, "/v1/messages", r.URL.Path)
	require.Equal(t, "beta=true", r.URL.RawQuery)
	require.Empty(t, r.Header.Get("X-Api-Key"), "the token stays in the sandbox")
	require.Equal(t, "2023-06-01", r.Header.Get("Anthropic-Version"))

	// bearer (openai)
	resp, body = do(env["OPENAI_BASE_URL"], "/models", map[string]string{"Authorization": "Bearer " + token})
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.Equal(t, "openai:body", body)
	require.Equal(t, "/v1/models", (<-tun.got).URL.Path)

	// basic auth (git)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env["ORC_EGRESS_GIT"]+"/acme/app.git/info/refs?service=git-upload-pack", nil)
	require.NoError(t, err)
	req.SetBasicAuth("orc", token)
	gresp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = gresp.Body.Close()
	require.Equal(t, http.StatusAccepted, gresp.StatusCode)
	r = <-tun.got
	require.Empty(t, r.Header.Get("Authorization"))

	require.NoError(t, sb.Destroy(ctx))
	require.True(t, drv.destroyed)
	_, err = http.Get(env["ANTHROPIC_BASE_URL"]) //nolint:noctx // test
	require.Error(t, err, "the gateway is down after Destroy")
}
