package fake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// SetWebhook makes the fake deliver a signed pull_request (issues,
// workflow_run) webhook to url after every change of a pull request
// (issue, workflow run), like a GitHub repository webhook (only the
// repository and the number, or the run's ID, head commit and pull
// requests, are sent: orc reconciles the rest).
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

// notifyRunLocked queues a workflow_run webhook delivery for a run of
// repo (its ID, head commit and pull requests, as listed by listRuns).
func (g *GitHub) notifyRunLocked(repo string, rn *run, action string) {
	payload, err := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": repo},
		"workflow_run": map[string]any{"id": rn.id, "head_sha": rn.HeadSHA, "pull_requests": g.runPullsLocked(repo, rn)}})
	if err != nil {
		panic(err)
	}
	g.deliverLocked("workflow_run", string(payload))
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
