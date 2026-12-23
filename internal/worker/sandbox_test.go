package worker_test

import (
	"context"
	"io"
	"net"
	"net/http"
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

// jobGateway answers with the job of the request's grant.
type jobGateway struct{}

func (jobGateway) ServeSandbox(w http.ResponseWriter, r *http.Request, access core.JobGrant) {
	_, _ = io.WriteString(w, access.Job+":"+r.Header.Get("Authorization"))
}

func TestSandboxToolServer(t *testing.T) {
	ctx := context.Background()
	drv := &loopSandbox{}
	sbs := worker.GatewayDriver{Driver: drv, Proxies: []worker.Proxy{proxy(t, "anthropic", anthropicEnv), proxy(t, "git", gitEnv)}, Local: map[string]core.LocalGateway{"orc": jobGateway{}}}
	for _, gw := range []string{"orc"} {
		_, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb0", Gateways: []string{gw}})
		require.ErrorContains(t, err, "is the worker's")
	}
	sb, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb1", Gateways: []string{"extra"}})
	require.NoError(t, err)
	require.Equal(t, core.SandboxSpec{ID: "sb1", Gateways: []string{"orc", "extra"}}, drv.spec, "only the tool server is a gateway: proxies have none")
	_, _, err = sb.Listen("orc")
	require.ErrorContains(t, err, "worker's gateway")
	_, _, err = sb.Listen("extra")
	require.NoError(t, err)

	// commands get only the environment they are given
	code, err := sb.Exec(ctx, core.SandboxExec{Args: []string{"x"}, Env: map[string]string{"X": "1"}})
	require.NoError(t, err)
	require.Equal(t, 7, code)
	require.Equal(t, map[string]string{"X": "1"}, drv.env)

	grant, err := sb.Grant(withGateways(core.JobGrant{Job: "job/1"}, "anthropic", "git", "orc"))
	require.NoError(t, err)
	other, err := sb.Grant(withGateways(core.JobGrant{Job: "job/2"}, "orc"))
	require.NoError(t, err)
	require.NotEqual(t, grant.Token, other.Token)
	require.Len(t, grant.Token, 64)
	require.Equal(t, map[string]string{"ANTHROPIC_API_KEY": "orc-sandbox", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "url.https://github.com/.insteadOf", "GIT_CONFIG_VALUE_0": "git@github.com:"}, grant.Env)
	require.Empty(t, grant.HTTPSProxy, "no entrance without hosts")
	noTools, err := sb.Grant(withGateways(core.JobGrant{}, "git"))
	require.NoError(t, err)
	require.Empty(t, noTools.ToolServerURL)

	do := func(base string, hdr map[string]string) (*http.Response, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/", strings.NewReader("body"))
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

	// the tool server: the grant's job, never the token
	_, body := do(grant.ToolServerURL, map[string]string{"Authorization": "Bearer " + grant.Token})
	require.Equal(t, "job/1:", body)
	_, body = do(other.ToolServerURL, map[string]string{"Authorization": "Bearer " + other.Token})
	require.Equal(t, "job/2:", body)

	// no token, wrong token: 401
	for _, hdr := range []map[string]string{nil, {"X-Api-Key": "nope"}, {"Authorization": "Bearer nope"}} {
		resp, _ := do(grant.ToolServerURL, hdr)
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		require.Equal(t, `Basic realm="orc"`, resp.Header.Get("WWW-Authenticate"))
	}

	// a token whose grant lacks the tool server: 403 naming it
	resp, body := do(grant.ToolServerURL, map[string]string{"Authorization": "Bearer " + noTools.Token})
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Contains(t, body, "the tool server")

	// a revoked token is refused
	sb.Revoke(grant.Token)
	resp, _ = do(grant.ToolServerURL, map[string]string{"Authorization": "Bearer " + grant.Token})
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	url := grant.ToolServerURL
	require.NoError(t, sb.Destroy(ctx))
	require.True(t, drv.destroyed)
	_, err = http.Get(url) //nolint:noctx // test
	require.Error(t, err, "the gateway is down after Destroy")
}

const (
	anthropicEnv = `return { ANTHROPIC_API_KEY: "orc-sandbox" }`
	openaiEnv    = `return { OPENAI_API_KEY: "orc-sandbox" }`
	gitEnv       = `return { GIT_CONFIG_COUNT: "1", GIT_CONFIG_KEY_0: "url.https://github.com/.insteadOf", GIT_CONFIG_VALUE_0: "git@github.com:" }`
)

func proxy(t *testing.T, name, env string) worker.Proxy {
	t.Helper()
	sc, err := script.Compile(name, nil, env)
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
	sb, err := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: []worker.Proxy{proxy(t, "a", `return { A: "1" }`), proxy(t, "b", `return { B: "2" }`), proxy(t, "c", ``)}}.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	g, err := sb.Grant(withGateways(core.JobGrant{}, "a", "b", "c"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"A": "1", "B": "2"}, g.Env)
}

func TestGrantScopesEnv(t *testing.T) {
	ctx := context.Background()
	// both proxies set Y: only a grant of both fails
	sb, err := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: []worker.Proxy{proxy(t, "a", `return { Y: "1" }`), proxy(t, "b", `return { Y: "2" }`)}}.Create(ctx, core.SandboxSpec{ID: "sb"})
	require.NoError(t, err)
	defer func() { _ = sb.Destroy(ctx) }()
	g, err := sb.Grant(withGateways(core.JobGrant{}, "a"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"Y": "1"}, g.Env)
	g, err = sb.Grant(core.JobGrant{})
	require.NoError(t, err)
	require.Empty(t, g.Env)
	_, err = sb.Grant(withGateways(core.JobGrant{}, "a", "b"))
	require.ErrorContains(t, err, "also set by")
}

// switchSandbox is a loopSandbox that sleeps and switches its image.
type switchSandbox struct {
	loopSandbox
	image    string
	switched []string
	caches   []core.CacheMount
	released []bool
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

func (s *switchSandbox) Caches() []core.CacheMount { return s.caches }
func (s *switchSandbox) SwitchCaches(_ context.Context, caches []core.CacheMount) error {
	s.caches = caches
	return nil
}
func (s *switchSandbox) ReleaseCaches(_ context.Context, succeeded bool) error {
	s.released = append(s.released, succeeded)
	return nil
}

// TestGatewaySandboxCapabilities: through the one wrapper the sleep, image and
// cache capabilities of the driver's sandbox are found and used; a sandbox
// without them is not offered them.
func TestGatewaySandboxCapabilities(t *testing.T) {
	ctx := context.Background()
	sb := &switchSandbox{image: "default"}
	spec := core.SandboxSpec{ID: "sb", Image: "big", Caches: []core.CacheMount{{Name: "cargo", Path: "~/.cargo"}}}
	got, err := worker.GatewayDriver{Driver: switchDriver{sb}}.Create(ctx, spec)
	require.NoError(t, err)
	require.Equal(t, "big", sb.spec.Image)
	require.Equal(t, spec.Caches, sb.spec.Caches, "the caches reach the driver")
	sleep, image, caches, rel := worker.Capabilities(got)
	require.True(t, sleep && image && caches && rel)
	sw, ok := got.(core.ImageSwitcher)
	require.True(t, ok)
	require.Equal(t, "default", sw.Image())
	require.NoError(t, sw.SwitchImage(ctx, "big"))
	require.Equal(t, []string{"big"}, sb.switched)
	require.Equal(t, "big", sw.Image())
	cs, ok := got.(core.CacheSwitcher)
	require.True(t, ok)
	require.NoError(t, cs.SwitchCaches(ctx, []core.CacheMount{{Name: "go", Path: "/go"}}))
	require.Equal(t, []core.CacheMount{{Name: "go", Path: "/go"}}, cs.Caches())
	cr, ok := got.(core.CacheReleaser)
	require.True(t, ok)
	require.NoError(t, cr.ReleaseCaches(ctx, true))
	require.NoError(t, cr.ReleaseCaches(ctx, false))
	require.Equal(t, []bool{true, false}, sb.released)

	// a sandbox with none of them: the flags are false and the methods fail
	plain, err := worker.GatewayDriver{Driver: &loopSandbox{}}.Create(ctx, core.SandboxSpec{ID: "sb2"})
	require.NoError(t, err)
	sleep, image, caches, rel = worker.Capabilities(plain)
	require.False(t, sleep || image || caches || rel)
	require.Error(t, plain.(core.Sleeper).Sleep(ctx))
	require.Error(t, plain.(core.ImageSwitcher).SwitchImage(ctx, "x"))
	require.Error(t, plain.(core.CacheSwitcher).SwitchCaches(ctx, nil))
	require.Error(t, plain.(core.CacheReleaser).ReleaseCaches(ctx, true))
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

// TestSandboxDynamicProxies: the proxies a sync replaces are read when a
// sandbox starts; a running sandbox keeps its own.
func TestSandboxDynamicProxies(t *testing.T) {
	ctx := context.Background()
	dynamic := []worker.Proxy{proxy(t, "loki", `return { LOKI: "1" }`)}
	sbs := worker.GatewayDriver{Driver: &loopSandbox{}, Proxies: []worker.Proxy{proxy(t, "git", gitEnv)}, Dynamic: func() []worker.Proxy { return dynamic }}
	first, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb1"})
	require.NoError(t, err)
	dynamic = nil
	second, err := sbs.Create(ctx, core.SandboxSpec{ID: "sb2"})
	require.NoError(t, err)
	g, err := first.Grant(withGateways(core.JobGrant{}, "loki"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"LOKI": "1"}, g.Env)
	g, err = second.Grant(withGateways(core.JobGrant{}, "loki"))
	require.NoError(t, err)
	require.Empty(t, g.Env, "the sandbox started after the sync has no loki")
	require.NoError(t, first.Destroy(ctx))
	require.NoError(t, second.Destroy(ctx))
}
