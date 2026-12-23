package worker

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/script"
)

// EnvTimeout bounds the JavaScript execution of one proxy's env script.
const EnvTimeout = 2 * time.Second

// EnvParams are the parameter names of an env script.
var EnvParams = []string{"url", "token"} //nolint:gochecknoglobals // constant list

// Proxy is a gateway in every sandbox, forwarding to the CP proxy of the same
// name; its Env script declares the variables a grant gives the commands.
type Proxy struct {
	Name string
	// Env runs at each grant with url and token and returns the variables
	// the commands get; nil: none.
	Env func(url, token string) (map[string]string, error)
	// Port is the fixed port of the gateway inside the sandbox; 0: automatic.
	Port int
	// NoToken makes the gateway accept requests without a token.
	NoToken bool
	// Hosts are the exact hosts the proxy claims: the entrance decrypts a
	// CONNECT to one when the grant includes the proxy.
	Hosts []string
	// Daemon lets the daemon token act for the proxy on the hosts a running
	// job is granted.
	Daemon bool
}

// GatewayDriver decorates a sandbox driver with the worker's gateways
// (core.GatewaySandboxes): the proxies, each tunnelled to the CP,
// and the tool server (Local, core.ToolServer), each served inside
// every sandbox at its own address. They take only the tokens the
// sandbox granted and has not revoked: random secrets the worker hands to
// the commands that need them. Processes on the host that know none get
// 401, so they cannot borrow the CP's credentials. Its sandboxes are
// core.Sandbox like any other: nothing reaches them but through that
// interface.
type GatewayDriver struct {
	Driver core.SandboxDriver
	Tunnel core.EgressTunnel
	// Proxies are the gateways to the CP's proxies.
	Proxies []Proxy
	// Dynamic, when set, returns more gateways, read when a sandbox starts
	// (the proxies of script plugins, which a sync replaces).
	Dynamic func() []Proxy
	// Local are the gateways the worker serves itself, by name.
	Local map[string]core.LocalGateway
	// Entrance serves the HTTPS_PROXY entrance in every sandbox, with a
	// sandbox CA installed at Create and Wake. Only a driver whose sandbox
	// has its own network (firecracker) sets it; the host driver has none.
	Entrance bool
	// Dialer opens the raw tunnels of the entrance (blocked addresses are
	// refused).
	Dialer Dialer
	Logger *slog.Logger
}

var _ core.GatewaySandboxes = GatewayDriver{}

// shutdownTimeout bounds the graceful stop of the gateway servers.
const shutdownTimeout = 5 * time.Second

// Create creates the sandbox and serves its gateways.
func (d GatewayDriver) Create(ctx context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	return d.open(ctx, spec, false)
}

// Attach re-opens the sleeping sandbox of spec.ID that the driver kept and
// serves its gateways again.
func (d GatewayDriver) Attach(ctx context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	return d.open(ctx, spec, true)
}

func (d GatewayDriver) open(ctx context.Context, spec core.SandboxSpec, attach bool) (core.GatewaySandbox, error) {
	logger := d.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	all := d.Proxies
	if d.Dynamic != nil {
		all = slices.Concat(all, d.Dynamic())
	}
	proxies := make([]string, len(all))
	envs := make(map[string]func(url, token string) (map[string]string, error), len(all))
	noToken := map[string]bool{}
	hostsOf := map[string][]string{}
	var ports map[string]int
	for i, p := range all {
		proxies[i] = p.Name
		envs[p.Name] = p.Env
		noToken[p.Name] = p.NoToken
		hostsOf[p.Name] = p.Hosts
		if p.Port != 0 {
			if ports == nil {
				ports = map[string]int{}
			}
			ports[p.Name] = p.Port
		}
	}
	gateways := append(slices.Clone(proxies), slices.Sorted(maps.Keys(d.Local))...)
	if d.Entrance {
		gateways = append(gateways, core.Entrance)
	}
	for _, gw := range spec.Gateways {
		if slices.Contains(gateways, gw) {
			return nil, fmt.Errorf("sandbox %s: gateway %s is the worker's", spec.ID, gw)
		}
	}
	inner := core.SandboxSpec{ID: spec.ID, Image: spec.Image, Gateways: append(slices.Clone(gateways), spec.Gateways...), Ports: ports}
	if d.Entrance {
		if inner.Ports == nil {
			inner.Ports = map[string]int{}
		}
		inner.Ports[core.Entrance] = core.EntrancePort
		var err error
		if inner.DaemonToken, err = newToken(); err != nil {
			return nil, err
		}
	}
	open := d.Driver.Create
	if attach {
		open = d.Driver.Attach
	}
	sb, err := open(ctx, inner)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.ID, err)
	}
	s := &gatewaySandbox{inner: sb, gateways: gateways, proxies: proxies, envs: envs, hostsOf: hostsOf, urls: map[string]string{}, grants: map[string]core.JobGrant{}}
	if d.Entrance {
		daemonToken := inner.DaemonToken
		if kept, ok := sb.(core.DaemonTokener); ok && attach && kept.DaemonToken() != "" {
			daemonToken = kept.DaemonToken()
		}
		// Create has a running sandbox to install the CA into; an attached
		// one sleeps, and Wake installs it
		if err := d.setupEntrance(ctx, s, daemonToken, all, !attach, logger.With("sandbox", spec.ID, "gateway", core.Entrance)); err != nil {
			_ = s.Destroy(ctx)
			return nil, fmt.Errorf("sandbox %s: %w", spec.ID, err)
		}
	}
	for _, gw := range gateways {
		lis, addr, err := sb.Listen(gw)
		if err != nil {
			_ = s.Destroy(ctx)
			return nil, fmt.Errorf("sandbox %s: gateway %s: %w", spec.ID, gw, err)
		}
		if gw == core.Entrance {
			s.entranceAddr = addr
			s.serveEntrance(lis, logger)
			continue
		}
		g := &gateway{name: gw, grants: s.access, logger: logger.With("sandbox", spec.ID, "gateway", gw)}
		if noToken[gw] {
			g.anonymous = s.anonymousAccess
		}
		if local, ok := d.Local[gw]; ok {
			g.local = local
		} else {
			g.tunnel = d.Tunnel
		}
		srv := &http.Server{Handler: g, ReadHeaderTimeout: 30 * time.Second}
		s.servers = append(s.servers, srv)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Warn("sandbox gateway", "sandbox", spec.ID, "gateway", gw, "error", err)
			}
		}()
		s.urls[gw] = "http://" + addr
	}
	sl, sleeps := sb.(core.Sleeper)
	sw, switches := sb.(core.ImageSwitcher)
	switch {
	case sleeps && switches:
		return &switchingGatewaySandbox{sleepingGatewaySandbox: &sleepingGatewaySandbox{gatewaySandbox: s, sleeper: sl}, switcher: sw}, nil
	case sleeps:
		return &sleepingGatewaySandbox{gatewaySandbox: s, sleeper: sl}, nil
	}
	return s, nil
}

// switchingGatewaySandbox is a sleepingGatewaySandbox over a sandbox that
// can also change its image.
type switchingGatewaySandbox struct {
	*sleepingGatewaySandbox
	switcher core.ImageSwitcher
}

var _ core.ImageSwitcher = (*switchingGatewaySandbox)(nil)

// Image returns the sandbox's current image.
func (s *switchingGatewaySandbox) Image() string { return s.switcher.Image() }

// SwitchImage changes the sandbox's image; it sleeps until Wake.
func (s *switchingGatewaySandbox) SwitchImage(ctx context.Context, image string) error {
	if err := s.switcher.SwitchImage(ctx, image); err != nil {
		return fmt.Errorf("sandbox switch image: %w", err)
	}
	return nil
}

// sleepingGatewaySandbox is a gatewaySandbox over a sandbox that can sleep:
// the gateway servers keep running while it sleeps.
type sleepingGatewaySandbox struct {
	*gatewaySandbox
	sleeper core.Sleeper
}

var _ core.Sleeper = (*sleepingGatewaySandbox)(nil)

// Sleep puts the sandbox to sleep.
func (s *sleepingGatewaySandbox) Sleep(ctx context.Context) error {
	if err := s.sleeper.Sleep(ctx); err != nil {
		return fmt.Errorf("sandbox sleep: %w", err)
	}
	return nil
}

// Wake starts the sandbox again.
func (s *sleepingGatewaySandbox) Wake(ctx context.Context) error {
	if err := s.sleeper.Wake(ctx); err != nil {
		return fmt.Errorf("sandbox wake: %w", err)
	}
	if s.entrance != nil {
		// the old CA is dropped: a woken sandbox trusts a new one
		if err := s.entrance.renewCA(ctx); err != nil {
			return fmt.Errorf("sandbox wake: %w", err)
		}
	}
	return nil
}

// gatewaySandbox is a sandbox with its gateway.
type gatewaySandbox struct {
	inner    core.Sandbox
	gateways []string
	// proxies are the names of the gateways that are proxies, in order.
	proxies []string
	envs    map[string]func(url, token string) (map[string]string, error)
	hostsOf map[string][]string
	urls    map[string]string
	servers []*http.Server
	wg      sync.WaitGroup
	mu      sync.Mutex
	grants  map[string]core.JobGrant
	// entrance is nil without the entrance (the host driver).
	entrance     *entrance
	entranceAddr string
}

// Grant issues a token for access.
func (s *gatewaySandbox) Grant(access core.JobGrant) (core.SandboxGrant, error) {
	token, err := newToken()
	if err != nil {
		return core.SandboxGrant{}, err
	}
	env, err := s.grantEnv(token, access)
	if err != nil {
		return core.SandboxGrant{}, err
	}
	var httpsProxy, bundle string
	if s.entranceGranted(access) {
		httpsProxy, bundle = s.entrance.proxyURL(token), caBundlePath
	}
	urls := map[string]string{}
	for gw, u := range s.urls {
		if access.Grants(gw) {
			urls[gw] = u
		}
	}
	s.mu.Lock()
	s.grants[token] = access
	s.mu.Unlock()
	return core.SandboxGrant{Token: token, URLs: urls, Env: env, HTTPSProxy: httpsProxy, CABundle: bundle}, nil
}

// Revoke makes the gateways refuse token.
func (s *gatewaySandbox) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.grants, token)
}

// entranceGranted reports whether the sandbox has the entrance and the grant
// includes a proxy with hosts.
func (s *gatewaySandbox) entranceGranted(access core.JobGrant) bool {
	if s.entrance == nil {
		return false
	}
	for name := range access.Access {
		if len(s.hostsOf[name]) > 0 {
			return true
		}
	}
	return false
}

// grantedToJob reports whether a running job's grant includes the proxy.
func (s *gatewaySandbox) grantedToJob(proxy string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.grants {
		if a.Grants(proxy) {
			return true
		}
	}
	return false
}

// access returns the access of a granted token.
func (s *gatewaySandbox) access(token string) (core.JobGrant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, a := range s.grants {
		if subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			return a, true
		}
	}
	return core.JobGrant{}, false
}

// anonymousAccess is the access of a request without a granted token to
// the gateway name: it is attributed to the jobs running in the sandbox. With
// no grant it is 401; with none that includes the gateway, 403; with one that
// does, that grant's access; with several, an empty access (no job, no push,
// no settings).
func (s *gatewaySandbox) anonymousAccess(name string) (core.JobGrant, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.grants) == 0 {
		return core.JobGrant{}, http.StatusUnauthorized
	}
	var granting []core.JobGrant
	for _, a := range s.grants {
		if a.Grants(name) {
			granting = append(granting, a)
		}
	}
	switch len(granting) {
	case 0:
		return core.JobGrant{}, http.StatusForbidden
	case 1:
		return granting[0], http.StatusOK
	}
	return core.JobGrant{}, http.StatusOK
}

// Listen serves a gateway of the spec; the worker's gateways are the
// gateway's.
func (s *gatewaySandbox) Listen(gateway string) (net.Listener, string, error) {
	if slices.Contains(s.gateways, gateway) {
		return nil, "", fmt.Errorf("gateway %s is served by the worker's gateway", gateway)
	}
	lis, addr, err := s.inner.Listen(gateway)
	if err != nil {
		return nil, "", fmt.Errorf("listen %s: %w", gateway, err)
	}
	return lis, addr, nil
}

// Exec runs the command; it reaches the gateways with a grant's Env.
func (s *gatewaySandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	code, err := s.inner.Exec(ctx, spec)
	if err != nil {
		return 0, fmt.Errorf("sandbox exec: %w", err)
	}
	return code, nil
}

// Destroy stops the gateway and destroys the sandbox.
func (s *gatewaySandbox) Destroy(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	for _, srv := range s.servers {
		_ = srv.Shutdown(sctx)
	}
	if s.entrance != nil {
		s.entrance.closeConns()
	}
	s.wg.Wait()
	if err := s.inner.Destroy(ctx); err != nil {
		return fmt.Errorf("sandbox destroy: %w", err)
	}
	return nil
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("sandbox token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// grantEnv runs the env script of every granted proxy and merges the maps; a variable
// set by two proxies, a script error and a timeout fail the grant.
func (s *gatewaySandbox) grantEnv(token string, access core.JobGrant) (map[string]string, error) {
	env := map[string]string{}
	owner := map[string]string{}
	if s.entranceGranted(access) {
		for k, v := range s.entrance.env(token) {
			owner[k] = core.Entrance
			env[k] = v
		}
	}
	for _, name := range s.proxies {
		if !access.Grants(name) {
			continue
		}
		if s.entrance == nil && len(s.hostsOf[name]) > 0 {
			continue // without the entrance a proxy with hosts has no sandbox side
		}
		var vars map[string]string
		if fn := s.envs[name]; fn != nil {
			var err error
			if vars, err = fn(s.urls[name], token); err != nil {
				return nil, fmt.Errorf("proxy %s: %w", name, err)
			}
		}
		for k, v := range vars {
			if prev, dup := owner[k]; dup {
				return nil, fmt.Errorf("proxy %s: env variable %s is also set by proxy %s", name, k, prev)
			}
			owner[k] = name
			env[k] = v
		}
	}
	return env, nil
}

// ScriptEnv wraps an env script (parameters EnvParams) into a Proxy.Env.
func ScriptEnv(sc *script.Script) func(url, token string) (map[string]string, error) {
	if sc == nil {
		return nil
	}
	return func(url, token string) (map[string]string, error) { return runEnv(sc, url, token) }
}

// runEnv runs one env script and checks it returned a map of strings.
func runEnv(sc *script.Script, url, token string) (map[string]string, error) {
	res, err := sc.Run(context.Background(), EnvTimeout, func(rt *goja.Runtime) error {
		if err := rt.Set("url", url); err != nil {
			return err //nolint:wrapcheck // wrapped by Run
		}
		return rt.Set("token", token) //nolint:wrapcheck // wrapped by Run
	})
	if err != nil {
		return nil, fmt.Errorf("env: %w", err)
	}
	if res == nil {
		return nil, nil
	}
	m, ok := res.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("env returned %T, not an object", res)
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("env variable %s is %T, not a string", k, v)
		}
		out[k] = str
	}
	return out, nil
}

// gateway serves one gateway of a sandbox: through the tunnel, or the
// worker's own.
type gateway struct {
	name   string
	grants func(token string) (core.JobGrant, bool)
	// anonymous, set only for a proxy with token none, gives the access of a
	// request without a granted token, or the status to refuse it with.
	anonymous func(name string) (core.JobGrant, int)
	tunnel    core.EgressTunnel
	local     core.LocalGateway
	logger    *slog.Logger
}

// dropHeaders never leave the sandbox: hop-by-hop headers and the
// sandbox's credentials.
var dropHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Authorization", "X-Api-Key",
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	access, ok := g.authorized(r)
	// a tokenless request was checked against the grants already
	checked := false
	if !ok && g.anonymous != nil {
		var code int
		access, code = g.anonymous(g.name)
		ok, checked = code == http.StatusOK, true
		if code == http.StatusForbidden {
			http.Error(w, "orc sandbox gateway: no job granted "+accessEntry(g.name), http.StatusForbidden)
			return
		}
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="orc"`)
		http.Error(w, "orc sandbox gateway: missing or wrong token", http.StatusUnauthorized)
		return
	}
	if !checked && !access.Grants(g.name) {
		http.Error(w, "orc sandbox gateway: the grant does not include "+accessEntry(g.name), http.StatusForbidden)
		return
	}
	if g.local != nil {
		r.Header.Del("Authorization")
		r.Header.Del("X-Api-Key")
		g.local.ServeSandbox(w, r, access)
		return
	}
	forward(w, r, g.tunnel, g.name, "", access, g.logger)
}

// forward sends the request of a sandbox through the tunnel to the proxy and
// copies the answer back, flushing every chunk: streamed answers
// (server-sent events) arrive as they are produced, and a request body streams
// to the control plane. host is the original host ("" for a gateway of one
// proxy). The sandbox's credentials never leave it, and the control plane
// sees the settings of the called proxy only.
func forward(w http.ResponseWriter, r *http.Request, tunnel core.EgressTunnel, proxy, host string, access core.JobGrant, logger *slog.Logger) {
	if settings, ok := access.Access[proxy]; ok {
		access.Access = map[string]map[string]any{proxy: settings}
	} else {
		access.Access = nil
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host, out.RequestURI = "", host, host, ""
	for _, h := range dropHeaders {
		out.Header.Del(h)
	}
	resp, err := tunnel.RoundTrip(r.Context(), proxy, access, out)
	if err != nil {
		logger.Warn("egress", "path", r.URL.Path, "error", err)
		http.Error(w, "orc sandbox gateway: the control plane is unreachable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				logger.Warn("egress body", "path", r.URL.Path, "error", err)
			}
			return
		}
	}
}

// authorized finds a granted token as a bearer token, an API key header
// or either part of basic auth.
func (g *gateway) authorized(r *http.Request) (core.JobGrant, bool) {
	var cands []string
	if v := r.Header.Get("X-Api-Key"); v != "" {
		cands = append(cands, v)
	}
	auth := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(auth, "Bearer "); ok {
		cands = append(cands, t)
	}
	if b, ok := strings.CutPrefix(auth, "Basic "); ok {
		if raw, err := base64.StdEncoding.DecodeString(b); err == nil {
			user, pass, _ := strings.Cut(string(raw), ":")
			cands = append(cands, user, pass)
		}
	}
	for _, c := range cands {
		if a, ok := g.grants(c); ok {
			return a, true
		}
	}
	return core.JobGrant{}, false
}

// accessEntry names what a grant lacks for the gateway: the sandbox.access
// entry of a proxy, or the tool server.
func accessEntry(gateway string) string {
	if gateway == core.ToolServer {
		return "the tool server"
	}
	return "sandbox.access." + gateway
}
