package edge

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
)

// ServiceDriver decorates a sandbox driver with the edge's services
// (core.ServiceSandboxes): the egress services, each tunnelled to the CP,
// and the tool server (Local, core.ToolServer), each served inside
// every sandbox at its own address. They take only the tokens the
// sandbox granted and has not revoked: random secrets the edge hands to
// the commands that need them. Processes on the host that know none get
// 401, so they cannot borrow the CP's credentials. Its sandboxes are
// core.Sandbox like any other: nothing reaches them but through that
// interface.
type ServiceDriver struct {
	Driver core.SandboxDriver
	Tunnel core.EgressTunnel
	// Egress are the egress services.
	Egress []string
	// Local are the services the edge serves itself, by name.
	Local  map[string]core.SandboxService
	Logger *slog.Logger
}

var _ core.ServiceSandboxes = ServiceDriver{}

// shutdownTimeout bounds the graceful stop of the gateway servers.
const shutdownTimeout = 5 * time.Second

// Create creates the sandbox and serves its services.
func (d ServiceDriver) Create(ctx context.Context, spec core.SandboxSpec) (core.ServiceSandbox, error) {
	return d.open(ctx, spec, d.Driver.Create)
}

// Attach re-opens the sleeping sandbox of spec.ID that the driver kept and
// serves its services again.
func (d ServiceDriver) Attach(ctx context.Context, spec core.SandboxSpec) (core.ServiceSandbox, error) {
	return d.open(ctx, spec, d.Driver.Attach)
}

func (d ServiceDriver) open(ctx context.Context, spec core.SandboxSpec, open func(context.Context, core.SandboxSpec) (core.Sandbox, error)) (core.ServiceSandbox, error) {
	logger := d.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	services := append(slices.Clone(d.Egress), slices.Sorted(maps.Keys(d.Local))...)
	for _, svc := range spec.Services {
		if slices.Contains(services, svc) {
			return nil, fmt.Errorf("sandbox %s: service %s is the edge's", spec.ID, svc)
		}
	}
	inner, err := open(ctx, core.SandboxSpec{ID: spec.ID, Services: append(slices.Clone(services), spec.Services...)})
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.ID, err)
	}
	s := &serviceSandbox{inner: inner, services: services, urls: map[string]string{}, grants: map[string]core.SandboxAccess{}}
	for _, svc := range services {
		lis, addr, err := inner.Listen(svc)
		if err != nil {
			_ = s.Destroy(ctx)
			return nil, fmt.Errorf("sandbox %s: service %s: %w", spec.ID, svc, err)
		}
		g := &gateway{service: svc, grants: s.access, logger: logger.With("sandbox", spec.ID, "service", svc)}
		if local, ok := d.Local[svc]; ok {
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
				logger.Warn("sandbox gateway", "sandbox", spec.ID, "service", svc, "error", err)
			}
		}()
		s.urls[svc] = "http://" + addr
	}
	if sl, ok := inner.(core.Sleeper); ok {
		return &sleepingServiceSandbox{serviceSandbox: s, sleeper: sl}, nil
	}
	return s, nil
}

// sleepingServiceSandbox is a serviceSandbox over a sandbox that can sleep:
// the gateway servers keep running while it sleeps.
type sleepingServiceSandbox struct {
	*serviceSandbox
	sleeper core.Sleeper
}

var _ core.Sleeper = (*sleepingServiceSandbox)(nil)

// Sleep puts the sandbox to sleep.
func (s *sleepingServiceSandbox) Sleep(ctx context.Context) error {
	if err := s.sleeper.Sleep(ctx); err != nil {
		return fmt.Errorf("sandbox sleep: %w", err)
	}
	return nil
}

// Wake starts the sandbox again.
func (s *sleepingServiceSandbox) Wake(ctx context.Context) error {
	if err := s.sleeper.Wake(ctx); err != nil {
		return fmt.Errorf("sandbox wake: %w", err)
	}
	return nil
}

// serviceSandbox is a sandbox with its gateway.
type serviceSandbox struct {
	inner    core.Sandbox
	services []string
	urls     map[string]string
	servers  []*http.Server
	wg       sync.WaitGroup
	mu       sync.Mutex
	grants   map[string]core.SandboxAccess
}

// Grant issues a token for access.
func (s *serviceSandbox) Grant(access core.SandboxAccess) (core.SandboxGrant, error) {
	token, err := newToken()
	if err != nil {
		return core.SandboxGrant{}, err
	}
	s.mu.Lock()
	s.grants[token] = access
	s.mu.Unlock()
	env := map[string]string{}
	for svc, base := range s.urls {
		serviceEnv(env, svc, base, token)
	}
	return core.SandboxGrant{Token: token, URLs: maps.Clone(s.urls), Env: env}, nil
}

// Revoke makes the services refuse token.
func (s *serviceSandbox) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.grants, token)
}

// access returns the access of a granted token.
func (s *serviceSandbox) access(token string) (core.SandboxAccess, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, a := range s.grants {
		if subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			return a, true
		}
	}
	return core.SandboxAccess{}, false
}

// Listen serves a service of the spec; the edge's services are the
// gateway's.
func (s *serviceSandbox) Listen(service string) (net.Listener, string, error) {
	if slices.Contains(s.services, service) {
		return nil, "", fmt.Errorf("service %s is served by the edge's gateway", service)
	}
	lis, addr, err := s.inner.Listen(service)
	if err != nil {
		return nil, "", fmt.Errorf("listen %s: %w", service, err)
	}
	return lis, addr, nil
}

// Exec runs the command; it reaches the services with a grant's Env.
func (s *serviceSandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	code, err := s.inner.Exec(ctx, spec)
	if err != nil {
		return 0, fmt.Errorf("sandbox exec: %w", err)
	}
	return code, nil
}

// Destroy stops the gateway and destroys the sandbox.
func (s *serviceSandbox) Destroy(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	for _, srv := range s.servers {
		_ = srv.Shutdown(sctx)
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

// serviceEnv adds the variables of one service: the generic
// ORC_SERVICE_<NAME> and those its usual clients read.
func serviceEnv(env map[string]string, service, base, token string) {
	env["ORC_SERVICE_"+strings.ToUpper(strings.ReplaceAll(service, "-", "_"))] = base
	switch service {
	case "anthropic":
		env["ANTHROPIC_BASE_URL"] = base
		env["ANTHROPIC_API_KEY"] = token
	case "openai":
		env["OPENAI_BASE_URL"] = base + "/v1"
		env["OPENAI_API_KEY"] = token
	case "git":
		// https://github.com/... remotes go through the gateway, with the
		// token as basic auth; the remote URL stays the real one.
		env["GIT_CONFIG_COUNT"] = "1"
		env["GIT_CONFIG_KEY_0"] = "url.http://orc:" + token + "@" + strings.TrimPrefix(base, "http://") + "/.insteadOf"
		env["GIT_CONFIG_VALUE_0"] = "https://github.com/"
	}
}

// gateway serves one service of a sandbox: through the tunnel, or the
// edge's own.
type gateway struct {
	service string
	grants  func(token string) (core.SandboxAccess, bool)
	tunnel  core.EgressTunnel
	local   core.SandboxService
	logger  *slog.Logger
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
	if g.local != nil {
		r.Header.Del("Authorization")
		r.Header.Del("X-Api-Key")
		g.local.ServeSandbox(w, r, access)
		return
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host, out.RequestURI = "", "", "", ""
	for _, h := range dropHeaders {
		out.Header.Del(h)
	}
	resp, err := g.tunnel.RoundTrip(r.Context(), g.service, access, out)
	if err != nil {
		g.logger.Warn("egress", "path", r.URL.Path, "error", err)
		http.Error(w, "orc sandbox gateway: the control plane is unreachable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	// flush every chunk: streamed answers (server-sent events) arrive as
	// they are produced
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
				g.logger.Warn("egress body", "path", r.URL.Path, "error", err)
			}
			return
		}
	}
}

// authorized finds a granted token as a bearer token, an API key header
// or either part of basic auth.
func (g *gateway) authorized(r *http.Request) (core.SandboxAccess, bool) {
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
	return core.SandboxAccess{}, false
}
