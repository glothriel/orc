package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"

	"orc/internal/core"
)

const (
	// defaultLifetime is the token lifetime when the realm sends no expires_in.
	defaultLifetime = 60 * time.Second
	// expiryMargin is how long before expiry a cached token is replaced.
	expiryMargin = 10 * time.Second
	maxTokenBody = 1 << 20
)

var repoPath = regexp.MustCompile(`^/v2/(.+)/(?:manifests|blobs|tags)(?:/|$)`)

// scopeFor is the token scope of a registry request path: a pull of the
// repository for /v2/<name>/manifests|blobs|tags/..., none otherwise.
func scopeFor(path string) string {
	if m := repoPath.FindStringSubmatch(path); m != nil {
		return "repository:" + m[1] + ":pull"
	}
	return ""
}

type tokenKey struct{ realm, service, scope string }

type cachedToken struct {
	token   string
	expires time.Time
}

// tokens fetches registry bearer tokens and caches them per (realm,
// service, scope).
type tokens struct {
	clock core.Clock
	http  *http.Client

	mu    sync.Mutex
	cache map[tokenKey]cachedToken
	calls map[tokenKey]*tokenCall
}

// tokenCall is one in-flight fetch shared by concurrent requests for a key.
type tokenCall struct {
	done chan struct{}
	tok  string
	err  error
}

func newTokens(clock core.Clock, hc *http.Client) *tokens {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &tokens{clock: clock, http: hc, cache: map[tokenKey]cachedToken{}, calls: map[tokenKey]*tokenCall{}}
}

func stringArg(m map[string]any, key string, required bool) (string, error) {
	v, ok := m[key]
	if !ok || v == nil || v == "" {
		if required {
			return "", fmt.Errorf("oci.token: %s is required", key)
		}
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("oci.token: %s must be a string", key)
	}
	return s, nil
}

// Func is the script function oci.token({realm, service, path, username, password}).
func (t *tokens) Func() func(ctx context.Context, args []any) (any, error) {
	return func(ctx context.Context, args []any) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("oci.token: expected one argument, an object")
		}
		m, ok := args[0].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("oci.token: expected one argument, an object")
		}
		realm, err := stringArg(m, "realm", true)
		if err != nil {
			return nil, err
		}
		service, err := stringArg(m, "service", true)
		if err != nil {
			return nil, fmt.Errorf("%w (realm %s)", err, realm)
		}
		path, err := stringArg(m, "path", true)
		if err != nil {
			return nil, fmt.Errorf("%w (realm %s)", err, realm)
		}
		user, err := stringArg(m, "username", true)
		if err != nil {
			return nil, fmt.Errorf("%w (realm %s)", err, realm)
		}
		pass, err := stringArg(m, "password", true)
		if err != nil {
			return nil, fmt.Errorf("%w (realm %s)", err, realm)
		}
		return t.token(ctx, realm, service, scopeFor(path), user, pass)
	}
}

func (t *tokens) token(ctx context.Context, realm, service, scope, user, pass string) (string, error) {
	key := tokenKey{realm, service, scope}
	now := t.clock.Now()
	t.mu.Lock()
	c, ok := t.cache[key]
	t.mu.Unlock()
	if ok && now.Before(c.expires) {
		return c.token, nil
	}
	t.mu.Lock()
	if c, ok := t.cache[key]; ok && t.clock.Now().Before(c.expires) {
		t.mu.Unlock()
		return c.token, nil
	}
	call := t.calls[key]
	if call == nil {
		call = &tokenCall{done: make(chan struct{})}
		t.calls[key] = call
		go t.run(key, call, realm, service, scope, user, pass)
	}
	t.mu.Unlock()
	select {
	case <-call.done:
		return call.tok, call.err
	case <-ctx.Done():
		return "", fmt.Errorf("oci.token: realm %s: %w", realm, ctx.Err())
	}
}

// run does the fetch shared by all callers of a key, so it takes no one
// caller's cancellation.
func (t *tokens) run(key tokenKey, call *tokenCall, realm, service, scope, user, pass string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tok, life, err := t.fetch(ctx, realm, service, scope, user, pass)
	t.mu.Lock()
	if err == nil {
		if life -= expiryMargin; life > 0 {
			t.cache[key] = cachedToken{token: tok, expires: t.clock.Now().Add(life)}
		}
	}
	delete(t.calls, key)
	t.mu.Unlock()
	call.tok, call.err = tok, err
	close(call.done)
}

func (t *tokens) fetch(ctx context.Context, realm, service, scope, user, pass string) (string, time.Duration, error) {
	u, err := url.Parse(realm)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", 0, fmt.Errorf("oci.token: realm %q is not a URL", realm)
	}
	q := u.Query()
	q.Set("service", service)
	if scope != "" {
		q.Set("scope", scope)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, fmt.Errorf("oci.token: realm %s: bad request", realm)
	}
	req.SetBasicAuth(user, pass)
	resp, err := t.http.Do(req)
	if err != nil {
		// url.Error carries the URL only, never the Basic header.
		return "", 0, fmt.Errorf("oci.token: realm %s: %w", realm, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("oci.token: realm %s: status %d", realm, resp.StatusCode)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenBody)).Decode(&body); err != nil {
		return "", 0, fmt.Errorf("oci.token: realm %s: bad response", realm)
	}
	tok := body.Token
	if tok == "" {
		tok = body.AccessToken
	}
	if tok == "" {
		return "", 0, fmt.Errorf("oci.token: realm %s: response has no token", realm)
	}
	life := defaultLifetime
	if body.ExpiresIn > 0 {
		life = time.Duration(body.ExpiresIn) * time.Second
	}
	return tok, life, nil
}
