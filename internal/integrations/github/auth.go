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
	"os"
	"path/filepath"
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

// tokenRefreshMargin: an installation token is renewed this long before
// it expires.
const tokenRefreshMargin = 5 * time.Minute

// App authenticates as a GitHub App installation: it signs an RS256 JWT
// with the app's private key, finds the installation of a repository and
// exchanges the JWT for an installation access token, cached until
// shortly before it expires.
type App struct {
	id    string
	key   *rsa.PrivateKey
	repo  string
	clock core.Clock
	jwt   *Client // the API authenticated with the app JWT

	mu      sync.Mutex
	token   string
	expires time.Time
}

// AppCredentials are the app ID and its private key.
type AppCredentials struct {
	ID  string
	Key *rsa.PrivateKey
}

// LoadAppDir reads <dir>/config.json ({"app_id": ...}) and
// <dir>/private-key.pem (PKCS#1 or PKCS#8).
func LoadAppDir(dir string) (AppCredentials, error) {
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return AppCredentials{}, fmt.Errorf("github app: %w", err)
	}
	var cfg struct {
		AppID json.Number `json:"app_id"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return AppCredentials{}, fmt.Errorf("github app config.json: %w", err)
	}
	if cfg.AppID == "" {
		return AppCredentials{}, errors.New("github app config.json: app_id is missing")
	}
	pemBytes, err := os.ReadFile(filepath.Join(dir, "private-key.pem"))
	if err != nil {
		return AppCredentials{}, fmt.Errorf("github app: %w", err)
	}
	key, err := ParsePrivateKey(pemBytes)
	if err != nil {
		return AppCredentials{}, err
	}
	return AppCredentials{ID: cfg.AppID.String(), Key: key}, nil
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
	a := &App{id: creds.ID, key: creds.Key, repo: repo, clock: clock}
	a.jwt = NewClientWithTokens(apiURL, appJWT{a: a}, hc)
	return a
}

// Token returns a valid installation token, creating a new one when the
// cached one expires within tokenRefreshMargin.
func (a *App) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && a.clock.Now().Add(tokenRefreshMargin).Before(a.expires) {
		return a.token, nil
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
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.jwt.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), map[string]any{}, &tok); err != nil {
		return "", fmt.Errorf("github app installation token: %w", err)
	}
	if tok.Token == "" {
		return "", errors.New("github app installation token: empty token")
	}
	a.token, a.expires = tok.Token, tok.ExpiresAt
	return a.token, nil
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
func (a *App) signJWT() (string, error) {
	now := a.clock.Now().Unix()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iss": a.id, "iat": now - 60, "exp": now + 540})
	if err != nil {
		return "", fmt.Errorf("github app jwt: %w", err)
	}
	signed := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("github app jwt: %w", err)
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// appJWT is the token source of the app endpoints (a fresh JWT per call).
type appJWT struct{ a *App }

func (j appJWT) Token(context.Context) (string, error) { return j.a.signJWT() }

// isBot reports whether a login is the configured bot.
func isBot(login, botLogin string) bool {
	return botLogin != "" && strings.EqualFold(login, botLogin)
}
