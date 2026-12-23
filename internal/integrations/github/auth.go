package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// TokenSource gives the bearer token of a GitHub API request.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed token (a personal access token).
type StaticToken string

// Token returns the token.
func (s StaticToken) Token(context.Context) (string, error) { return string(s), nil }

// RefToken is a token read through a resolver at each use (a personal
// access token kept in a secret store).
type RefToken struct {
	Resolve func(ctx context.Context, ref string) (string, error)
	Ref     string
}

// Token resolves the ref.
func (r RefToken) Token(ctx context.Context) (string, error) {
	v, err := r.Resolve(ctx, r.Ref)
	if err != nil {
		return "", fmt.Errorf("github token: %w", err)
	}
	if v == "" {
		return "", fmt.Errorf("github token: %s is empty", r.Ref)
	}
	return v, nil
}

// tokenRefreshMargin: an installation token is renewed this long before
// it expires.
const tokenRefreshMargin = 5 * time.Minute

// App authenticates as a GitHub App installation: it signs an RS256 JWT
// with the app's private key, finds the installation of a repository and
// exchanges the JWT for an installation access token, cached until
// shortly before it expires.
type App struct {
	creds func(ctx context.Context) (AppCredentials, error)
	repo  string
	clock core.Clock
	jwt   *Client // the API authenticated with the app JWT

	mu     sync.Mutex
	tokens map[string]cachedToken // by scope key; "" is the unnarrowed token
}

type cachedToken struct {
	token   string
	expires time.Time
}

// TokenScope narrows an installation token: Repositories are repository
// names (without the owner) within the installation, Permissions is
// GitHub's permission map (name to "read", "write" or "admin"). The zero
// value is no narrowing.
type TokenScope struct {
	Repositories []string
	Permissions  map[string]string
}

// IsZero reports whether the scope narrows nothing.
func (s TokenScope) IsZero() bool { return len(s.Repositories) == 0 && len(s.Permissions) == 0 }

// key is the cache key of the scope: sorted repositories and permissions.
func (s TokenScope) key() string {
	repos := slices.Sorted(slices.Values(s.Repositories))
	b, _ := json.Marshal([]any{repos, s.Permissions}) // map keys are sorted
	return string(b)
}

func (s TokenScope) String() string {
	repos := slices.Sorted(slices.Values(s.Repositories))
	return fmt.Sprintf("repositories %v, permissions %v", repos, s.Permissions)
}

// ScopedTokenSource is a TokenSource that can give a token narrowed to a
// scope. A personal access token cannot be narrowed, so StaticToken and
// RefToken do not implement it.
type ScopedTokenSource interface {
	TokenSource
	ScopedToken(ctx context.Context, scope TokenScope) (string, error)
}

// AppCredentials are the app ID and its private key.
type AppCredentials struct {
	ID  string
	Key *rsa.PrivateKey
}

// ParseAppCredentials validates the app ID (a positive decimal integer)
// and parses the PEM private key (PKCS#1 or PKCS#8).
func ParseAppCredentials(id string, pemBytes []byte) (AppCredentials, error) {
	n, err := strconv.ParseUint(id, 10, 63)
	if err != nil || n == 0 {
		return AppCredentials{}, fmt.Errorf("github app id %q is not a positive integer", id)
	}
	key, err := ParsePrivateKey(pemBytes)
	if err != nil {
		return AppCredentials{}, err
	}
	return AppCredentials{ID: id, Key: key}, nil
}

// ParsePrivateKey parses a PEM RSA private key (PKCS#1 or PKCS#8).
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github app private key: no PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github app private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github app private key: not an RSA key")
	}
	return rk, nil
}

// NewApp returns the token source of the app installation that covers
// repo (org/name, or org/* for the organization's installation); apiURL
// and hc as for NewClient.
func NewApp(apiURL string, creds AppCredentials, repo string, clock core.Clock, hc *http.Client) *App {
	return NewLazyApp(apiURL, func(context.Context) (AppCredentials, error) { return creds, nil }, repo, clock, hc)
}

// NewLazyApp is NewApp with credentials read at each JWT signing, so a
// rotated app ID or private key is followed.
func NewLazyApp(apiURL string, creds func(ctx context.Context) (AppCredentials, error), repo string, clock core.Clock, hc *http.Client) *App {
	a := &App{creds: creds, repo: repo, clock: clock}
	a.jwt = NewClientWithTokens(apiURL, appJWT{a: a}, hc)
	return a
}

// Token returns a valid installation token, creating a new one when the
// cached one expires within tokenRefreshMargin.
func (a *App) Token(ctx context.Context) (string, error) {
	return a.ScopedToken(ctx, TokenScope{})
}

// ScopedToken returns an installation token narrowed to scope, cached per
// scope until tokenRefreshMargin before it expires.
func (a *App) ScopedToken(ctx context.Context, scope TokenScope) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := ""
	if !scope.IsZero() {
		key = scope.key()
	}
	if c, ok := a.tokens[key]; ok && c.token != "" && a.clock.Now().Add(tokenRefreshMargin).Before(c.expires) {
		return c.token, nil
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	path := fmt.Sprintf("/repos/%s/installation", a.repo)
	if org, ok := strings.CutSuffix(a.repo, "/*"); ok {
		path = fmt.Sprintf("/orgs/%s/installation", org)
	}
	if err := a.jwt.do(ctx, http.MethodGet, path, nil, &inst); err != nil {
		return "", fmt.Errorf("github app installation of %s: %w", a.repo, err)
	}
	body := map[string]any{}
	if len(scope.Repositories) > 0 {
		body["repositories"] = scope.Repositories
	}
	if len(scope.Permissions) > 0 {
		body["permissions"] = scope.Permissions
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.jwt.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), body, &tok); err != nil {
		if scope.IsZero() {
			return "", fmt.Errorf("github app installation token: %w", err)
		}
		return "", fmt.Errorf("github app installation token for %s: %w", scope, err)
	}
	if tok.Token == "" {
		return "", errors.New("github app installation token: empty token")
	}
	if a.tokens == nil {
		a.tokens = map[string]cachedToken{}
	}
	a.tokens[key] = cachedToken{token: tok.Token, expires: tok.ExpiresAt}
	return tok.Token, nil
}

// Account is the owner of the installation: the organization or user of
// the repository the App was made for.
func (a *App) Account() string {
	owner, _, _ := strings.Cut(a.repo, "/")
	return owner
}

// BotLogin returns the login of the app's bot account (<slug>[bot]).
func (a *App) BotLogin(ctx context.Context) (string, error) {
	var app struct {
		Slug string `json:"slug"`
	}
	if err := a.jwt.do(ctx, http.MethodGet, "/app", nil, &app); err != nil {
		return "", fmt.Errorf("github app: %w", err)
	}
	if app.Slug == "" {
		return "", errors.New("github app: no slug")
	}
	return app.Slug + "[bot]", nil
}

// signJWT returns the RS256 JWT of the app: iss = app ID, iat = now - 60 s
// (clock skew), exp = now + 540 s (GitHub accepts at most 10 minutes).
func (a *App) signJWT(ctx context.Context) (string, error) {
	creds, err := a.creds(ctx)
	if err != nil {
		return "", err
	}
	now := a.clock.Now().Unix()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iss": creds.ID, "iat": now - 60, "exp": now + 540})
	if err != nil {
		return "", fmt.Errorf("github app jwt: %w", err)
	}
	signed := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, creds.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("github app jwt: %w", err)
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// appJWT is the token source of the app endpoints (a fresh JWT per call).
type appJWT struct{ a *App }

func (j appJWT) Token(ctx context.Context) (string, error) { return j.a.signJWT(ctx) }

// isBot reports whether a login is the configured bot.
func isBot(login, botLogin string) bool {
	return botLogin != "" && strings.EqualFold(login, botLogin)
}
