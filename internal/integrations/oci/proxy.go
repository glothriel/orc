package oci

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/secret"
)

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%q is not an absolute URL", s)
	}
	return nil
}

// registryProxy is the proxy of one registry: GET and HEAD only, with a
// bearer token from the realm of the registry's 401 challenge.
type registryProxy struct {
	name    string
	base    *url.URL
	reg     Registry
	secrets *secret.Resolver
	tokens  *tokens
	http    *http.Client

	mu        sync.Mutex
	challenge *challenge
}

type challenge struct{ realm, service string }

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

func newProxy(name string, r Registry, s *secret.Resolver, tk *tokens) (*registryProxy, error) {
	if err := checkURL(r.URL); err != nil {
		return nil, fmt.Errorf("config: plugins.oci.registries.%s.url: %w", name, err)
	}
	u, _ := url.Parse(r.URL)
	return &registryProxy{name: name, base: u, reg: r, secrets: s, tokens: tk, http: &http.Client{Timeout: 30 * time.Second}}, nil
}

// discover reads realm and service from the 401 of GET <url>/v2/.
func (p *registryProxy) discover(ctx context.Context) (challenge, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.challenge != nil {
		return *p.challenge, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.base.String(), "/")+"/v2/", nil)
	if err != nil {
		return challenge{}, fmt.Errorf("registry challenge: %w", err)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return challenge{}, fmt.Errorf("registry challenge: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	h := resp.Header.Get("Www-Authenticate")
	if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return challenge{}, fmt.Errorf("registry challenge: status %d without a bearer challenge", resp.StatusCode)
	}
	ch := challenge{}
	for _, m := range challengeParam.FindAllStringSubmatch(h, -1) {
		switch strings.ToLower(m[1]) {
		case "realm":
			ch.realm = m[2]
		case "service":
			ch.service = m[2]
		}
	}
	if ch.realm == "" {
		return challenge{}, fmt.Errorf("registry challenge: no realm")
	}
	p.challenge = &ch
	return ch, nil
}

// Prepare refuses methods but GET and HEAD, otherwise points the request at
// the registry with a bearer token for its repository.
func (p *registryProxy) Prepare(ctx context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return fmt.Errorf("%w: %s: %s is not allowed", cp.ErrRefused, ProxyName(p.name), req.Method)
	}
	tok, err := p.bearer(ctx, scopeFor(req.URL.Path))
	if err != nil {
		return err
	}
	req.URL.Scheme, req.URL.Host = p.base.Scheme, p.base.Host
	req.Host = p.base.Host
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// bearer returns a bearer token for scope, with the registry's credentials
// and the realm of its challenge. Errors wrap cp.ErrScript.
func (p *registryProxy) bearer(ctx context.Context, scope string) (string, error) {
	fail := func(err error) (string, error) {
		return "", fmt.Errorf("proxy %s: %w: %w", ProxyName(p.name), cp.ErrScript, err)
	}
	if p.secrets == nil {
		return fail(fmt.Errorf("no secret resolver"))
	}
	user, err := p.secrets.Resolve(ctx, p.reg.Username)
	if err != nil {
		return fail(err)
	}
	pass, err := p.secrets.Resolve(ctx, p.reg.Password)
	if err != nil {
		return fail(err)
	}
	ch, err := p.discover(ctx)
	if err != nil {
		return fail(err)
	}
	tok, err := p.tokens.token(ctx, ch.realm, ch.service, scope, user, pass)
	if err != nil {
		return fail(err)
	}
	return tok, nil
}
