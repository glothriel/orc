package fake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"
)

// SetWebhook makes the fake deliver a signed pull_request (issues) webhook
// to url after every change of a pull request (issue), like a GitHub
// repository webhook
// (only the repository and the number are sent: orc reconciles the rest).
// An empty url turns delivery off. Deliveries run in the background; a
// failed one is lost, as with GitHub.
func (g *GitHub) SetWebhook(url, secret string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hookURL, g.hookSecret = url, secret
}

// Handler returns the HTTP handler of the fake (for a server on a fixed
// address; Server starts one on a random port).
func (g *GitHub) Handler() http.Handler { return g.handler() }

// notifyLocked queues a webhook delivery for a changed pull request.
func (g *GitHub) notifyLocked(p *PR) {
	g.deliverLocked("pull_request", fmt.Sprintf(`{"action":"edited","repository":{"full_name":%q},"pull_request":{"number":%d}}`, p.Repo, p.Number))
}

// notifyIssueLocked queues a webhook delivery for a changed issue.
func (g *GitHub) notifyIssueLocked(is *Issue) {
	g.deliverLocked("issues", fmt.Sprintf(`{"action":"edited","repository":{"full_name":%q},"issue":{"number":%d}}`, is.Repo, is.Number))
}

func (g *GitHub) deliverLocked(event, payload string) {
	if g.hookURL == "" {
		return
	}
	body := []byte(payload)
	mac := hmac.New(sha256.New, []byte(g.hookSecret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	url := g.hookURL
	g.hooks.Add(1)
	go func() {
		defer g.hooks.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sig)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
}
