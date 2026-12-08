// Package bw is a pure-Go client of the Bitwarden Secrets Manager, written
// from docs/integrations/bitwarden-protocol.md.
package bw

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultIdentityURL and DefaultAPIURL are the US cloud.
	DefaultIdentityURL = "https://identity.bitwarden.com"
	DefaultAPIURL      = "https://api.bitwarden.com"

	expiryMargin = time.Minute
	maxBody      = 1 << 20
)

// Client reads secrets with a machine account access token.
type Client struct {
	identityURL, apiURL string
	id, secret          string
	tokEnc, tokMAC      []byte
	http                *http.Client
	now                 func() time.Time

	mu     sync.Mutex
	bearer string
	expiry time.Time
	orgEnc []byte
	orgMAC []byte
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// New parses the access token and returns a client. Empty URLs use the
// defaults. Errors never contain the token.
func New(token, identityURL, apiURL string, opts ...Option) (*Client, error) {
	id, secret, seed, err := parseToken(token)
	if err != nil {
		return nil, err
	}
	if identityURL == "" {
		identityURL = DefaultIdentityURL
	}
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	c := &Client{
		identityURL: strings.TrimRight(identityURL, "/"),
		apiURL:      strings.TrimRight(apiURL, "/"),
		id:          id, secret: secret,
		http: &http.Client{Timeout: 30 * time.Second},
		now:  time.Now,
	}
	c.tokEnc, c.tokMAC = deriveTokenKey(seed)
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F'):
			return false
		}
	}
	return true
}

func parseToken(token string) (id, secret string, seed []byte, err error) {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) != 3 || parts[0] != "0" || !isUUID(parts[1]) {
		return "", "", nil, ErrMalformedToken
	}
	secret, key, ok := strings.Cut(parts[2], ":")
	if !ok || secret == "" || strings.Contains(secret, ".") || key == "" {
		return "", "", nil, ErrMalformedToken
	}
	seed, derr := base64.StdEncoding.DecodeString(key)
	if derr != nil || len(seed) != 16 {
		return "", "", nil, ErrMalformedToken
	}
	return parts[1], secret, seed, nil
}

// Get returns the decrypted value of the secret with the given id.
func (c *Client) Get(ctx context.Context, id string) (string, error) {
	val, status, err := c.fetch(ctx, id)
	if err != nil {
		return "", err
	}
	if status == http.StatusUnauthorized {
		c.invalidate()
		val, status, err = c.fetch(ctx, id)
		if err != nil {
			return "", err
		}
		if status == http.StatusUnauthorized {
			return "", ErrUnauthorized
		}
	}
	return val, nil
}

func (c *Client) invalidate() {
	c.mu.Lock()
	c.bearer = ""
	c.mu.Unlock()
}

// session returns a valid bearer and organization key, logging in when due.
// Concurrent callers share one login through the mutex.
func (c *Client) session(ctx context.Context) (bearer string, enc, mac []byte, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bearer == "" || !c.now().Before(c.expiry.Add(-expiryMargin)) {
		if err := c.login(ctx); err != nil {
			return "", nil, nil, err
		}
	}
	return c.bearer, c.orgEnc, c.orgMAC, nil
}

func (c *Client) login(ctx context.Context) error {
	c.bearer = ""
	form := url.Values{
		"scope":         {"api.secrets"},
		"client_id":     {c.id},
		"client_secret": {c.secret},
		"grant_type":    {"client_credentials"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.identityURL+"/identity/connect/token", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("login request invalid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, status, err := c.do(req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("login failed: status %d", status)
	}
	var r struct {
		AccessToken      string `json:"access_token"`
		ExpiresIn        int64  `json:"expires_in"`
		EncryptedPayload string `json:"encrypted_payload"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%w: body is not JSON", ErrLoginIncomplete)
	}
	switch {
	case r.AccessToken == "":
		return fmt.Errorf("%w: access_token", ErrLoginIncomplete)
	case r.ExpiresIn <= 0:
		return fmt.Errorf("%w: expires_in", ErrLoginIncomplete)
	case r.EncryptedPayload == "":
		return fmt.Errorf("%w: encrypted_payload", ErrLoginIncomplete)
	}
	received := c.now()
	pt, err := decryptEncString(r.EncryptedPayload, c.tokEnc, c.tokMAC)
	if err != nil {
		return err
	}
	var p struct {
		EncryptionKey string `json:"encryptionKey"`
	}
	if json.Unmarshal(pt, &p) != nil {
		return ErrLoginPayloadInvalid
	}
	key, err := base64.StdEncoding.DecodeString(p.EncryptionKey)
	if err != nil || len(key) != 64 {
		return ErrLoginPayloadInvalid
	}
	c.orgEnc, c.orgMAC = key[:32], key[32:]
	c.bearer = r.AccessToken
	c.expiry = received.Add(time.Duration(r.ExpiresIn) * time.Second)
	return nil
}

// do sends the request and reads a bounded body. Transport errors are
// reduced to a message without the URL's query or any credential.
func (c *Client) do(req *http.Request) ([]byte, int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return nil, 0, fmt.Errorf("request to %s: %w", req.URL.Host, ctxErr)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("request to %s failed: %w", req.URL.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, fmt.Errorf("reading response from %s: %w", req.URL.Host, err)
	}
	return body, resp.StatusCode, nil
}

// fetch does one secret request; a 401 is returned as a status, not an error.
func (c *Client) fetch(ctx context.Context, id string) (string, int, error) {
	bearer, enc, mac, err := c.session(ctx)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiURL+"/secrets/"+url.PathEscape(id), nil)
	if err != nil {
		return "", 0, errors.New("secret request invalid")
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	body, status, err := c.do(req)
	if err != nil {
		return "", 0, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return "", status, nil
	case http.StatusForbidden:
		return "", status, fmt.Errorf("%w: %s", ErrAccessDenied, id)
	case http.StatusNotFound:
		return "", status, fmt.Errorf("%w: %s", ErrSecretNotFound, id)
	default:
		return "", status, fmt.Errorf("secret request failed: status %d", status)
	}
	var r struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(body, &r) != nil || r.Value == "" {
		return "", status, ErrSecretIncomplete
	}
	pt, err := decryptEncString(r.Value, enc, mac)
	if err != nil {
		return "", status, err
	}
	if !utf8.Valid(pt) {
		return "", status, ErrSecretNotText
	}
	return string(pt), status, nil
}
