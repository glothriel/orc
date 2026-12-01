package fake

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"time"
)

// SetWebhook makes the fake deliver a jira:issue_updated webhook to url
// (the full /hooks/jira/<token> URL) after every change of an issue (only
// the key is sent: orc reconciles the rest). An empty url turns delivery
// off. Deliveries run in the background; a failed one is lost, as with
// Jira.
func (j *Jira) SetWebhook(url string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.hookURL = url
}

// Handler returns the HTTP handler of the fake (for a server on a fixed
// address; Server starts one on a random port). baseURL is the address
// the server is reachable at (used in comment URLs).
func (j *Jira) Handler(baseURL string) http.Handler {
	j.mu.Lock()
	j.baseURL = baseURL
	j.mu.Unlock()
	return j.handler()
}

// notifyLocked queues a webhook delivery for a changed issue.
func (j *Jira) notifyLocked(is *Issue) {
	if j.hookURL == "" {
		return
	}
	body := []byte(fmt.Sprintf(`{"webhookEvent":"jira:issue_updated","issue":{"key":%q}}`, is.Key))
	url := j.hookURL
	j.hooks.Add(1)
	go func() {
		defer j.hooks.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
}
