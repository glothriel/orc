package worker_test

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
	"orc/internal/script"
	"orc/internal/worker"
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

func (d *loopSandbox) Recover(context.Context) ([]string, error) { return nil, nil }

func (d *loopSandbox) Attach(context.Context, core.SandboxSpec) (core.Sandbox, error) {
	return nil, core.ErrSandboxGone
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

// recordingTunnel answers with what it got and keeps the request and its
// access.
type recordingTunnel struct {
	got    chan *http.Request
	access chan core.JobGrant
}

func (t recordingTunnel) RoundTrip(_ context.Context, gateway string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	t.got <- req
	t.access <- access
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	rec.WriteHeader(http.StatusAccepted)
	_, _ = rec.WriteString(gateway + ":" + string(b))
	return rec.Result(), nil
}

// jobGateway answers with the job of the request's grant.
type jobGateway struct{}

func (jobGateway) ServeSandbox(w http.ResponseWriter, r *http.Request, access core.JobGrant) {
	_, _ = io.WriteString(w, access.Job+":"+r.Header.Get("Authorization"))
}

func TestSandboxGateway(t *testing.T) {
	ctx := context.Background()
	drv := &loopSandbox{}
	tun := recordingTunnel{got: make(chan *http.Request, 10), access: make(chan core.JobGrant, 10)}
	sbs := worker.GatewayDriver{Driver: drv, Tunnel: tun, Proxies: []worker.Proxy{proxy(t, "anthropic", anthropicEnv), proxy(t, "openai", openaiEnv), proxy(t, "git", gitEnv)}, Local: map[string]core.LocalGateway{"orc": jobGateway{}}}
	for _, gw := range []string{"git", "orc"} {
		_, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb0", Gateways: []string{gw}})
		require.ErrorContains(t, err, "is the worker's")
	}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb1", Gateways: []string{"extra"}})
	require.NoError(t, err)
	require.Equal(t, core.SandboxSpec{ID: "sb1", Gateways: []string{"anthropic", "openai", "git", "orc", "extra"}}, drv.spec)
	for _, gw := range []string{"git", "orc"} {
		_, _, err = sb.Listen(gw)
		require.ErrorContains(t, err, "worker's gateway")
	}
	_, _, err = sb.Listen("extra")
	require.NoError(t, err)

	// commands get only the environment they are given
	code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"x"}, Env: map[string]string{"X": "1"}})
	require.NoError(t, err)
	require.Equal(t, 7, code)
	require.Equal(t, map[string]string{"X": "1"}, drv.env)

	pushes := []core.PushRef{{Repo: "acme/app", Branch: "bot/1"}}
	grant, err := sb.Grant(withGateways(core.JobGrant{Job: "job/1", Push: pushes}, "anthropic", "openai", "git", "orc"))
	require.NoError(t, err)
	other, err := sb.Grant(withGateways(core.JobGrant{Job: "job/2"}, "anthropic", "openai", "git", "orc"))
	require.NoError(t, err)
	require.NotEqual(t, grant.Token, other.Token)
	env, token := grant.Env, grant.Token
	require.Len(t, token, 64)
	require.Equal(t, token, env["ANTHROPIC_API_KEY"])
	require.Equal(t, token, env["OPENAI_API_KEY"])
	require.NotContains(t, env, "ORC_SERVICE_ANTHROPIC")
	require.Equal(t, grant.URLs["anthropic"], env["ANTHROPIC_BASE_URL"])
	require.Equal(t, grant.URLs["openai"]+"/v1", env["OPENAI_BASE_URL"])
	for k := range env {
		require.NotContains(t, k, "ORC_SERVICE_")
		require.NotContains(t, k, "ORC_")
	}
	require.Equal(t, "https://github.com/", env["GIT_CONFIG_VALUE_0"])
	gitBase := strings.TrimPrefix(grant.URLs["git"], "http://")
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
	require.Equal(t, withGateways(core.JobGrant{Job: "job/1", Push: pushes}, "anthropic", "orc"), <-tun.access, "the grant's access goes with the request, the called proxy's settings only")

	// bearer (openai)
	resp, body = do(env["OPENAI_BASE_URL"], "/models", map[string]string{"Authorization": "Bearer " + token})
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	require.Equal(t, "openai:body", body)
	require.Equal(t, "/v1/models", (<-tun.got).URL.Path)
	<-tun.access

	// basic auth (git)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, grant.URLs["git"]+"/acme/app.git/info/refs?service=git-upload-pack", nil)
	require.NoError(t, err)
	req.SetBasicAuth("orc", token)
	gresp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = gresp.Body.Close()
	require.Equal(t, http.StatusAccepted, gresp.StatusCode)
	r = <-tun.got
	<-tun.access
	require.Empty(t, r.Header.Get("Authorization"))

	// the tool server: the grant's job, never the token
	_, body = do(grant.URLs["orc"], "/", map[string]string{"Authorization": "Bearer " + token})
	require.Equal(t, "job/1:", body)
	_, body = do(other.URLs["orc"], "/", map[string]string{"Authorization": "Bearer " + other.Token})
	require.Equal(t, "job/2:", body)
	resp, _ = do(grant.URLs["orc"], "/", nil)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// a revoked token is refused everywhere
	sb.Revoke(token)
	for _, gw := range []string{"anthropic", "orc"} {
		resp, _ = do(grant.URLs[gw], "/", map[string]string{"Authorization": "Bearer " + token})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	require.Empty(t, tun.got)

	require.NoError(t, sb.Destroy(ctx))
	require.True(t, drv.destroyed)
	_, err = http.Get(env["ANTHROPIC_BASE_URL"]) //nolint:noctx // test
	require.Error(t, err, "the gateway is down after Destroy")
}

const (
	anthropicEnv = `return { ANTHROPIC_BASE_URL: url, ANTHROPIC_API_KEY: token }`
	openaiEnv    = `return { OPENAI_BASE_URL: url + "/v1", OPENAI_API_KEY: token }`
	gitEnv       = `return { GIT_CONFIG_COUNT: "1", GIT_CONFIG_KEY_0: "url.http://orc:" + token + "@" + url.replace("http://", "") + "/.insteadOf", GIT_CONFIG_VALUE_0: "https://github.com/" }`
)

func proxy(t *testing.T, name, env string) worker.Proxy {
	t.Helper()
	sc, err := script.Compile(name, worker.EnvParams, env)
	require.NoError(t, err)
	return worker.Proxy{Name: name, Env: worker.ScriptEnv(sc)}
}

func TestGrantEnvFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		proxies []worker.Proxy
		want    string
	}{
		{"conflict", []worker.Proxy{proxy(t, "a", `return { X: "1", Y: "1" }`), proxy(t, "b", `return { Y: "2" }`)}, "proxy b: env variable Y is also set by proxy a"},
		{"throw", []worker.Proxy{proxy(t, "a", `throw new Error("boom")`)}, "proxy a: env: "},
		{"timeout", []worker.Proxy{proxy(t, "slow", `while (true) {}`)}, "proxy slow: env: "},
		{"not an object", []worker.Proxy{proxy(t, "a", `return "x"`)}, "proxy a: env returned string"},
		{"not a string", []worker.Proxy{proxy(t, "a", `return { X: 1 }`)}, "proxy a: env variable X is"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb, err := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: tc.proxies}.Create(ctx, core.SandboxSpec{ID: "sb"})
			require.NoError(t, err)
			defer func() { _ = sb.Destroy(ctx) }()
			_, err = sb.Grant(withGateways(core.JobGrant{}, "a", "b", "slow"))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestGrantEnvMerges(t *testing.T) {
	ctx := context.Background()
	sb, err := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: []worker.Proxy{proxy(t, "a", `return { A: url }`), proxy(t, "b", `return { B: token }`), proxy(t, "c", ``)}}.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	g, err := sb.Grant(withGateways(core.JobGrant{}, "a", "b", "c"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"A": g.URLs["a"], "B": g.Token}, g.Env)
	require.Len(t, g.URLs, 3)
}

func TestGrantScopesURLsAndEnv(t *testing.T) {
	ctx := context.Background()
	// both proxies set Y: only a grant of both fails
	sb, err := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: []worker.Proxy{proxy(t, "a", `return { Y: "1" }`), proxy(t, "b", `return { Y: "2" }`)}}.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	g, err := sb.Grant(withGateways(core.JobGrant{}, "a"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"Y": "1"}, g.Env)
	require.Len(t, g.URLs, 1)
	require.Contains(t, g.URLs, "a")
	g, err = sb.Grant(core.JobGrant{})
	require.NoError(t, err)
	require.Empty(t, g.Env)
	require.Empty(t, g.URLs)
	_, err = sb.Grant(withGateways(core.JobGrant{}, "a", "b"))
	require.ErrorContains(t, err, "also set by")
}

func TestGatewayRefusesUngranted(t *testing.T) {
	ctx := context.Background()
	tun := recordingTunnel{got: make(chan *http.Request, 10), access: make(chan core.JobGrant, 10)}
	sbs := worker.GatewayDriver{Driver: &loopSandbox{}, Tunnel: tun, Proxies: []worker.Proxy{proxy(t, "anthropic", anthropicEnv), proxy(t, "git", gitEnv)}, Local: map[string]core.LocalGateway{"orc": jobGateway{}}}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	gitOnly, err := sb.Grant(withGateways(core.JobGrant{}, "git"))
	require.NoError(t, err)
	none, err := sb.Grant(core.JobGrant{})
	require.NoError(t, err)
	// the URLs of a grant name only its gateways; the others are found by listing the sandbox's
	all, err := sb.Grant(withGateways(core.JobGrant{}, "anthropic", "git", "orc"))
	require.NoError(t, err)
	status := func(base, token string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusForbidden, status(all.URLs["anthropic"], gitOnly.Token))
	require.Equal(t, http.StatusForbidden, status(all.URLs["orc"], gitOnly.Token))
	require.Equal(t, http.StatusAccepted, status(all.URLs["git"], gitOnly.Token))
	for _, gw := range []string{"anthropic", "git", "orc"} {
		require.Equal(t, http.StatusForbidden, status(all.URLs[gw], none.Token), gw)
	}
	require.Equal(t, http.StatusAccepted, status(all.URLs["anthropic"], all.Token))
	require.Len(t, tun.got, 2, "only the granted requests reach the tunnel")
}

func TestGatewayDriverPassesFixedPorts(t *testing.T) {
	drv := &loopSandbox{}
	a, b := proxy(t, "a", ``), proxy(t, "b", ``)
	b.Port = 12000
	_, err := worker.GatewayDriver{Driver: drv, Proxies: []worker.Proxy{a, b}}.Create(context.Background(), core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"b": 12000}, drv.spec.Ports)
}

func TestSandboxGatewayTokenNone(t *testing.T) {
	ctx := context.Background()
	tun := recordingTunnel{got: make(chan *http.Request, 10), access: make(chan core.JobGrant, 10)}
	open := proxy(t, "mirror", anthropicEnv)
	open.NoToken = true
	sbs := worker.GatewayDriver{Driver: &loopSandbox{}, Tunnel: tun, Proxies: []worker.Proxy{open, proxy(t, "closed", openaiEnv)}}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()

	get := func(base string, hdr map[string]string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v2/", nil)
		require.NoError(t, err)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	g1, err := sb.Grant(withGateways(core.JobGrant{Job: "job/1", Push: []core.PushRef{{Repo: "a/b", Branch: "x"}}}, "mirror", "closed"))
	require.NoError(t, err)
	mirror, closed := g1.URLs["mirror"], g1.URLs["closed"]
	require.Equal(t, http.StatusAccepted, get(mirror, map[string]string{"Authorization": "Basic Zm9vOmJhcg=="}))
	r := <-tun.got
	require.Empty(t, r.Header.Get("Authorization"))
	<-tun.access

	// one grant: its access
	require.Equal(t, http.StatusAccepted, get(mirror, nil))
	<-tun.got
	require.Equal(t, "job/1", (<-tun.access).Job)
	// a gateway without none still wants the token
	require.Equal(t, http.StatusUnauthorized, get(closed, nil))

	// a grant of another proxy does not change who the mirror's request is from
	g2, err := sb.Grant(withGateways(core.JobGrant{Job: "job/2"}, "closed"))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, get(mirror, nil))
	<-tun.got
	require.Equal(t, "job/1", (<-tun.access).Job)

	// several granting jobs: no job, no push, no settings
	g3, err := sb.Grant(withGateways(core.JobGrant{Job: "job/3"}, "mirror"))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, get(mirror, nil))
	<-tun.got
	require.Equal(t, core.JobGrant{}, <-tun.access)

	// no grant includes the proxy: 403 naming the entry
	sb.Revoke(g1.Token)
	sb.Revoke(g3.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mirror+"/v2/", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Contains(t, string(body), "sandbox.access.mirror")

	// no grant: 401
	sb.Revoke(g2.Token)
	require.Equal(t, http.StatusUnauthorized, get(mirror, nil))
	require.Empty(t, tun.got)
}

// switchSandbox is a loopSandbox that sleeps and switches its image.
type switchSandbox struct {
	loopSandbox
	image    string
	switched []string
}

func (s *switchSandbox) Sleep(context.Context) error { return nil }
func (s *switchSandbox) Wake(context.Context) error  { return nil }
func (s *switchSandbox) Image() string               { return s.image }
func (s *switchSandbox) SwitchImage(_ context.Context, image string) error {
	s.switched = append(s.switched, image)
	s.image = image
	return nil
}

type switchDriver struct{ sb *switchSandbox }

func (d switchDriver) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	d.sb.spec = spec
	return d.sb, nil
}
func (switchDriver) Recover(context.Context) ([]string, error) { return nil, nil }
func (switchDriver) Attach(context.Context, core.SandboxSpec) (core.Sandbox, error) {
	return nil, core.ErrSandboxGone
}

func TestGatewaySandboxForwardsImageSwitcher(t *testing.T) {
	sb := &switchSandbox{image: "default"}
	got, err := worker.GatewayDriver{Driver: switchDriver{sb}}.Create(context.Background(), core.SandboxSpec{ID: "sb", Image: "big"})
	require.NoError(t, err)
	require.Equal(t, "big", sb.spec.Image)
	_, ok := got.(core.Sleeper)
	require.True(t, ok)
	sw, ok := got.(core.ImageSwitcher)
	require.True(t, ok)
	require.Equal(t, "default", sw.Image())
	require.NoError(t, sw.SwitchImage(context.Background(), "big"))
	require.Equal(t, []string{"big"}, sb.switched)
	require.Equal(t, "big", sw.Image())

	// a sandbox that does not switch is not wrapped as one
	plain, err := worker.GatewayDriver{Driver: &loopSandbox{}}.Create(context.Background(), core.SandboxSpec{ID: "sb2"})
	require.NoError(t, err)
	_, ok = plain.(core.ImageSwitcher)
	require.False(t, ok)
}

// withGateways grants the access the named gateways: proxies (without
// settings) and the tool server.
func withGateways(a core.JobGrant, gateways ...string) core.JobGrant {
	for _, g := range gateways {
		if g == core.ToolServer {
			a.Tools = true
			continue
		}
		if a.Access == nil {
			a.Access = map[string]map[string]any{}
		}
		a.Access[g] = map[string]any{}
	}
	return a
}

func TestGatewayForbiddenNamesEntry(t *testing.T) {
	ctx := context.Background()
	tun := recordingTunnel{got: make(chan *http.Request, 10), access: make(chan core.JobGrant, 10)}
	sbs := worker.GatewayDriver{Driver: &loopSandbox{}, Tunnel: tun, Proxies: []worker.Proxy{proxy(t, "anthropic", anthropicEnv), proxy(t, "git", gitEnv)}}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	gitOnly, err := sb.Grant(withGateways(core.JobGrant{}, "git"))
	require.NoError(t, err)
	all, err := sb.Grant(withGateways(core.JobGrant{}, "anthropic", "git"))
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, all.URLs["anthropic"]+"/", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+gitOnly.Token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Contains(t, string(body), "sandbox.access.anthropic")
}

// TestSandboxDynamicProxies: the gateways a sync replaces are read when a
// sandbox starts; a running sandbox keeps its own.
func TestSandboxDynamicProxies(t *testing.T) {
	ctx := context.Background()
	dynamic := []worker.Proxy{proxy(t, "loki", `return { LOKI_ADDR: url }`)}
	drv := &loopSandbox{}
	sbs := worker.GatewayDriver{Driver: drv, Proxies: []worker.Proxy{proxy(t, "git", gitEnv)}, Dynamic: func() []worker.Proxy { return dynamic }}
	first, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb1"})
	require.NoError(t, err)
	require.Equal(t, []string{"git", "loki"}, drv.spec.Gateways)
	dynamic = nil
	_, err = sbs.Create(ctx, core.SandboxSpec{ID: "sb2"})
	require.NoError(t, err)
	require.Equal(t, []string{"git"}, drv.spec.Gateways)
	require.NoError(t, first.Destroy(ctx))
}

func (t recordingTunnel) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	return t.RoundTrip(ctx, proxy, core.JobGrant{}, req)
}
