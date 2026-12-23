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

	"orc/internal/core"
	"orc/internal/script"
)

// EnvTimeout bounds the JavaScript execution of one proxy's env script.
const EnvTimeout = 2 * time.Second

// Proxy is the sandbox side of a CP proxy of the same name: the hosts the
// entrance decrypts for it and the variables a grant gives the commands.
type Proxy struct {
	Name string
	// Env runs at each grant and returns the variables the commands get;
	// nil: none.
	Env func() (map[string]string, error)
	// Hosts are the exact hosts the proxy claims: the entrance decrypts a
	// CONNECT to one when the grant includes the proxy.
	Hosts []string
	// Daemon lets the daemon token act for the proxy on the hosts a running
	// job is granted.
	Daemon bool
}

// GatewayDriver decorates a sandbox driver with the worker's gateways
// (core.GatewaySandboxes): the entrance, which tunnels the hosts of the
// proxies to the CP, and the tool server (Local, core.ToolServer), each served
// inside every sandbox at its own address. They take only the tokens the
// sandbox granted and has not revoked: random secrets the worker hands to
// the commands that need them. Processes on the host that know none get
// 401, so they cannot borrow the CP's credentials. Its sandboxes are
// core.Sandbox like any other: nothing reaches them but through that
// interface.
type GatewayDriver struct {
	Driver core.SandboxDriver
	Tunnel core.EgressTunnel
	// Proxies are the sandbox sides of the CP's proxies.
	Proxies []Proxy
	// Dynamic, when set, returns more proxies, read when a sandbox starts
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
	envs := make(map[string]func() (map[string]string, error), len(all))
	hostsOf := map[string][]string{}
	for i, p := range all {
		proxies[i] = p.Name
		envs[p.Name] = p.Env
		hostsOf[p.Name] = p.Hosts
	}
	gateways := slices.Sorted(maps.Keys(d.Local))
	if d.Entrance {
		gateways = append(gateways, core.Entrance)
	}
	for _, gw := range spec.Gateways {
		if slices.Contains(gateways, gw) {
			return nil, fmt.Errorf("sandbox %s: gateway %s is the worker's", spec.ID, gw)
		}
	}
	inner := core.SandboxSpec{ID: spec.ID, Image: spec.Image, Caches: spec.Caches, Gateways: append(slices.Clone(gateways), spec.Gateways...)}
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
	s := &gatewaySandbox{inner: sb, gateways: gateways, proxies: proxies, envs: envs, hostsOf: hostsOf, grants: map[string]core.JobGrant{}}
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
		g := &gateway{name: gw, grants: s.access, local: d.Local[gw]}
		srv := &http.Server{Handler: g, ReadHeaderTimeout: 30 * time.Second}
		s.servers = append(s.servers, srv)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Warn("sandbox gateway", "sandbox", spec.ID, "gateway", gw, "error", err)
			}
		}()
		if gw == core.ToolServer {
			s.toolServerURL = "http://" + addr
		}
	}
	c := &capSandbox{gatewaySandbox: s}
	c.sleeper, _ = sb.(core.Sleeper)
	c.switcher, _ = sb.(core.ImageSwitcher)
	c.cacher, _ = sb.(core.CacheSwitcher)
	c.releaser, _ = sb.(core.CacheReleaser)
	return c, nil
}

// capabilities are the optional abilities of a sandbox that the worker's
// slot reads: what the driver's sandbox implements.
type capabilities struct {
	sleep, image, caches, releaseCaches bool
}

// capable is a sandbox that reports its capabilities: the wrapper.
type capable interface{ capabilities() capabilities }

// capsOf returns the capabilities of sb: those the wrapper reports, else
// those of the methods sb has itself.
func capsOf(sb core.Sandbox) capabilities {
	if c, ok := sb.(capable); ok {
		return c.capabilities()
	}
	_, sleep := sb.(core.Sleeper)
	_, image := sb.(core.ImageSwitcher)
	_, caches := sb.(core.CacheSwitcher)
	_, rel := sb.(core.CacheReleaser)
	return capabilities{sleep: sleep, image: image, caches: caches, releaseCaches: rel}
}

// capSandbox is the one wrapper of a gatewaySandbox: it has the methods of
// sleeping, switching the image and the caches, and releasing the caches for
// every sandbox, and capabilities says which of them the driver's sandbox
// has. A method the inner sandbox lacks fails; the worker asks first.
type capSandbox struct {
	*gatewaySandbox
	sleeper  core.Sleeper
	switcher core.ImageSwitcher
	cacher   core.CacheSwitcher
	releaser core.CacheReleaser
}

var (
	_ core.Sleeper       = (*capSandbox)(nil)
	_ core.ImageSwitcher = (*capSandbox)(nil)
	_ core.CacheSwitcher = (*capSandbox)(nil)
	_ core.CacheReleaser = (*capSandbox)(nil)
	_ capable            = (*capSandbox)(nil)
)

var errNoCapability = errors.New("the sandbox does not support it")

func (s *capSandbox) capabilities() capabilities {
	return capabilities{sleep: s.sleeper != nil, image: s.switcher != nil, caches: s.cacher != nil, releaseCaches: s.releaser != nil}
}

// Sleep puts the sandbox to sleep.
func (s *capSandbox) Sleep(ctx context.Context) error {
	if s.sleeper == nil {
		return fmt.Errorf("sandbox sleep: %w", errNoCapability)
	}
	if err := s.sleeper.Sleep(ctx); err != nil {
		return fmt.Errorf("sandbox sleep: %w", err)
	}
	return nil
}

// Wake starts the sandbox again.
func (s *capSandbox) Wake(ctx context.Context) error {
	if s.sleeper == nil {
		return fmt.Errorf("sandbox wake: %w", errNoCapability)
	}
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

// Image returns the sandbox's current image.
func (s *capSandbox) Image() string {
	if s.switcher == nil {
		return ""
	}
	return s.switcher.Image()
}

// SwitchImage changes the sandbox's image; it sleeps until Wake.
func (s *capSandbox) SwitchImage(ctx context.Context, image string) error {
	if s.switcher == nil {
		return fmt.Errorf("sandbox switch image: %w", errNoCapability)
	}
	if err := s.switcher.SwitchImage(ctx, image); err != nil {
		return fmt.Errorf("sandbox switch image: %w", err)
	}
	return nil
}

// Caches returns the caches attached to the sandbox.
func (s *capSandbox) Caches() []core.CacheMount {
	if s.cacher == nil {
		return nil
	}
	return s.cacher.Caches()
}

// SwitchCaches attaches the caches the sandbox lacks; it sleeps until Wake.
func (s *capSandbox) SwitchCaches(ctx context.Context, caches []core.CacheMount) error {
	if s.cacher == nil {
		return fmt.Errorf("sandbox switch caches: %w", errNoCapability)
	}
	if err := s.cacher.SwitchCaches(ctx, caches); err != nil {
		return fmt.Errorf("sandbox switch caches: %w", err)
	}
	return nil
}

// ReleaseCaches returns the disks of the sandbox or discards them.
func (s *capSandbox) ReleaseCaches(ctx context.Context, succeeded bool) error {
	if s.releaser == nil {
		return fmt.Errorf("sandbox release caches: %w", errNoCapability)
	}
	if err := s.releaser.ReleaseCaches(ctx, succeeded); err != nil {
		return fmt.Errorf("sandbox release caches: %w", err)
	}
	return nil
}

// gatewaySandbox is a sandbox with its gateway.
type gatewaySandbox struct {
	inner    core.Sandbox
	gateways []string
	// proxies are the names of the gateways that are proxies, in order.
	proxies []string
	envs    map[string]func() (map[string]string, error)
	hostsOf map[string][]string
	// toolServerURL is the address of the tool server in the sandbox.
	toolServerURL string
	servers       []*http.Server
	wg            sync.WaitGroup
	mu            sync.Mutex
	grants        map[string]core.JobGrant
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
	toolServer := ""
	if access.Grants(core.ToolServer) {
		toolServer = s.toolServerURL
	}
	s.mu.Lock()
	s.grants[token] = access
	s.mu.Unlock()
	return core.SandboxGrant{Token: token, ToolServerURL: toolServer, Env: env, HTTPSProxy: httpsProxy, CABundle: bundle}, nil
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
			if vars, err = fn(); err != nil {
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

// ScriptEnv wraps an env script (no parameters) into a Proxy.Env.
func ScriptEnv(sc *script.Script) func() (map[string]string, error) {
	if sc == nil {
		return nil
	}
	return func() (map[string]string, error) { return runEnv(sc) }
}

// runEnv runs one env script and checks it returned a map of strings.
func runEnv(sc *script.Script) (map[string]string, error) {
	res, err := sc.Run(context.Background(), EnvTimeout, nil)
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

// gateway serves the tool server of a sandbox: the worker's own gateway.
type gateway struct {
	name   string
	grants func(token string) (core.JobGrant, bool)
	local  core.LocalGateway
}

// dropHeaders never leave the sandbox: hop-by-hop headers and the
// sandbox's credentials.
var dropHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Authorization", "X-Api-Key",
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	access, ok := g.authorized(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="orc"`)
		http.Error(w, "orc sandbox gateway: missing or wrong token", http.StatusUnauthorized)
		return
	}
	if !access.Grants(g.name) {
		http.Error(w, "orc sandbox gateway: the grant does not include "+accessEntry(g.name), http.StatusForbidden)
		return
	}
	r.Header.Del("Authorization")
	r.Header.Del("X-Api-Key")
	g.local.ServeSandbox(w, r, access)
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
