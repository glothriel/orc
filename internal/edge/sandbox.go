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
	"net/http"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// SandboxSession is a sandbox with its egress gateway: every service of
// the spec is served inside the sandbox and goes through the tunnel to
// the CP, but only with the session's token, a fresh random secret
// handed to the sandbox in Env. Processes on the host that do not know
// it get 401, so they cannot borrow the CP's credentials.
type SandboxSession struct {
	Sandbox core.Sandbox
	// Env is the environment of commands in the sandbox: per service
	// ORC_EGRESS_<SERVICE>=<base URL>, plus the variables its clients
	// read (anthropic, openai, git).
	Env map[string]string

	token   string
	servers []*http.Server
	wg      sync.WaitGroup
}

// shutdownTimeout bounds the graceful stop of the gateway servers.
const shutdownTimeout = 5 * time.Second

// StartSandbox creates a sandbox and serves its services through tunnel.
func StartSandbox(ctx context.Context, driver core.SandboxDriver, tunnel core.EgressTunnel, spec core.SandboxSpec, logger *slog.Logger) (*SandboxSession, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	sb, err := driver.Create(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.ID, err)
	}
	s := &SandboxSession{Sandbox: sb, Env: map[string]string{}, token: token}
	for _, svc := range spec.Services {
		lis, addr, err := sb.Listen(svc)
		if err != nil {
			_ = s.Close(ctx)
			return nil, fmt.Errorf("sandbox %s: service %s: %w", spec.ID, svc, err)
		}
		srv := &http.Server{Handler: &gateway{service: svc, token: token, tunnel: tunnel, logger: logger.With("sandbox", spec.ID, "service", svc)}, ReadHeaderTimeout: 30 * time.Second}
		s.servers = append(s.servers, srv)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Warn("sandbox gateway", "sandbox", spec.ID, "service", svc, "error", err)
			}
		}()
		serviceEnv(s.Env, svc, "http://"+addr, token)
	}
	return s, nil
}

// Close stops the gateway and destroys the sandbox.
func (s *SandboxSession) Close(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	for _, srv := range s.servers {
		_ = srv.Shutdown(sctx)
	}
	s.wg.Wait()
	if err := s.Sandbox.Destroy(ctx); err != nil {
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
// ORC_EGRESS_<SERVICE> and those its usual clients read.
func serviceEnv(env map[string]string, service, base, token string) {
	env["ORC_EGRESS_"+strings.ToUpper(strings.ReplaceAll(service, "-", "_"))] = base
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

// gateway serves one service of a sandbox.
type gateway struct {
	service string
	token   string
	tunnel  core.EgressTunnel
	logger  *slog.Logger
}

// dropHeaders never leave the sandbox: hop-by-hop headers and the
// sandbox's credentials.
var dropHeaders = []string{ //nolint:gochecknoglobals // constant list
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Authorization", "X-Api-Key",
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="orc"`)
		http.Error(w, "orc sandbox gateway: missing or wrong token", http.StatusUnauthorized)
		return
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host, out.RequestURI = "", "", "", ""
	for _, h := range dropHeaders {
		out.Header.Del(h)
	}
	resp, err := g.tunnel.RoundTrip(r.Context(), g.service, out)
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

// authorized finds the token as a bearer token, an API key header or
// either part of basic auth.
func (g *gateway) authorized(r *http.Request) bool {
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
		if subtle.ConstantTimeCompare([]byte(c), []byte(g.token)) == 1 {
			return true
		}
	}
	return false
}
