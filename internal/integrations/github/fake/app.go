package fake

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// App makes the fake a GitHub App host: the app endpoints (GET /app,
// GET /repos/{owner}/{repo}/installation, POST
// /app/installations/{id}/access_tokens) require an RS256 JWT signed with
// the key of Public and issued by ID; the access token they hand out is
// the fake's token, valid for TokenTTL (default 1 h).
type App struct {
	ID             string
	Slug           string
	Public         *rsa.PublicKey
	InstallationID int64
	TokenTTL       time.Duration
}

// SetApp turns the app endpoints on.
func (g *GitHub) SetApp(a App) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a.TokenTTL == 0 {
		a.TokenTTL = time.Hour
	}
	g.app = &a
}

// AccessTokens returns how many installation tokens the fake handed out.
func (g *GitHub) AccessTokens() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokensIssued
}

func appEndpoint(r *http.Request) bool {
	return r.URL.Path == "/app" || strings.HasPrefix(r.URL.Path, "/app/") || strings.HasSuffix(r.URL.Path, "/installation")
}

// checkJWTLocked verifies the bearer JWT of an app endpoint.
func (g *GitHub) checkJWTLocked(auth string) error {
	if g.app == nil {
		return errors.New("no app configured")
	}
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	parts := strings.Split(tok, ".")
	if !ok || len(parts) != 3 {
		return errors.New("a JSON web token could not be decoded")
	}
	enc := base64.RawURLEncoding
	var header struct {
		Alg string `json:"alg"`
	}
	if err := decodePart(parts[0], &header); err != nil || header.Alg != "RS256" {
		return errors.New("bad JWT header")
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		return errors.New("bad JWT signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(g.app.Public, crypto.SHA256, sum[:], sig); err != nil {
		return errors.New("JWT signature does not match")
	}
	var claims struct {
		Iss json.RawMessage `json:"iss"`
		Iat int64           `json:"iat"`
		Exp int64           `json:"exp"`
	}
	if err := decodePart(parts[1], &claims); err != nil {
		return errors.New("bad JWT claims")
	}
	now := g.clock.Now().Unix()
	if strings.Trim(string(claims.Iss), `"`) != g.app.ID {
		return fmt.Errorf("JWT iss %s is not the app %s", claims.Iss, g.app.ID)
	}
	if claims.Iat > now || claims.Exp <= now || claims.Exp-claims.Iat > 660 {
		return errors.New("the exp claim ('exp') is too far in the future or expired")
	}
	return nil
}

func decodePart(part string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return fmt.Errorf("jwt: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("jwt: %w", err)
	}
	return nil
}

func (g *GitHub) getApp(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"id": g.app.ID, "slug": g.app.Slug})
}

func (g *GitHub) getInstallation(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"id": g.app.InstallationID, "app_id": g.app.ID})
}

func (g *GitHub) createAccessToken(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != fmt.Sprint(g.app.InstallationID) {
		writeErr(w, http.StatusNotFound, "Not Found")
		return
	}
	g.tokensIssued++
	writeJSON(w, http.StatusCreated, map[string]any{"token": g.token, "expires_at": g.clock.Now().Add(g.app.TokenTTL).UTC().Format(time.RFC3339)})
}
