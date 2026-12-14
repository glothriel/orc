// Package github is the GitHub integration: a REST client, the event
// source (poller and webhooks) and differ for pull requests, and the
// pull request, comment and repository file boundaries of the nodes.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// SourceName is the name of the source and EntityRef.Source.
const SourceName = "github"

// Config configures the source (orc.yaml github section with the
// secrets resolved; the credentials live in the Client).
type Config struct {
	APIURL        string
	BotLogin      string
	WebhookSecret string
	// BotLookup, when set, gives the bot login per use (instead of
	// BotLogin); WebhookSecretFunc gives the webhook secret per webhook
	// request (instead of WebhookSecret).
	BotLookup         func(ctx context.Context) (string, error)
	WebhookSecretFunc func(ctx context.Context) (string, error)
	Repos             []string
	// Trusted decides which human actors are trusted (see Trusted).
	Trusted Trusted
}

// Client is a minimal GitHub REST client.
type Client struct {
	base   string
	tokens TokenSource
	http   *http.Client
}

// NewClient returns a client of the API at apiURL (https://api.github.com
// when empty) authenticated with a fixed token.
func NewClient(apiURL, token string, hc *http.Client) *Client {
	return NewClientWithTokens(apiURL, StaticToken(token), hc)
}

// NewClientWithTokens returns a client whose every request asks tokens
// for its bearer token (an App installation, see NewApp).
func NewClientWithTokens(apiURL string, tokens TokenSource, hc *http.Client) *Client {
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{base: strings.TrimRight(apiURL, "/"), tokens: tokens, http: hc}
}

// StatusError is a non-2xx answer of the API.
type StatusError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("github %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// do sends a request; a JSON body is encoded from in and a JSON answer
// decoded into out (when not nil). 404 wraps core.ErrNotFound.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	b, err := c.raw(ctx, method, path, in, "application/vnd.github+json")
	if err != nil {
		return err
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("github %s %s: decode: %w", method, path, err)
	}
	return nil
}

func (c *Client) raw(ctx context.Context, method, path string, in any, accept string) ([]byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("github %s %s: encode: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: read: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		var msg struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &msg)
		return nil, statusErr(&StatusError{Method: method, Path: path, Status: resp.StatusCode, Message: msg.Message})
	}
	return b, nil
}

// list fetches every page of a list endpoint (100 per page).
func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; ; page++ {
		var items []T
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), nil, &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < 100 {
			return all, nil
		}
	}
}

// splitTarget parses "org/repo#12".
func splitTarget(target string) (string, int, error) {
	repo, num, ok := strings.Cut(target, "#")
	var n int
	if ok {
		_, err := fmt.Sscanf(num, "%d", &n)
		ok = err == nil && n > 0
	}
	if !ok || strings.Count(repo, "/") != 1 {
		return "", 0, fmt.Errorf("github target %q: expected org/repo#N", target)
	}
	return repo, n, nil
}

type user struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type repository struct {
	DefaultBranch string `json:"default_branch"`
	Description   string `json:"description"`
}

type label struct {
	Name string `json:"name"`
}

type pull struct {
	Number    int       `json:"number"`
	HTMLURL   string    `json:"html_url"`
	State     string    `json:"state"`
	Merged    bool      `json:"merged"`
	MergedBy  *user     `json:"merged_by"`
	Labels    []label   `json:"labels"`
	User      user      `json:"user"`
	UpdatedAt time.Time `json:"updated_at"`
	// MergeableState is null while GitHub computes it.
	MergeableState *string `json:"mergeable_state"`
	Head           struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

type issue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	Labels    []label   `json:"labels"`
	ClosedBy  *user     `json:"closed_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// issueEvent is an entry of /issues/{n}/events (pull requests included);
// only labeled events are read.
type issueEvent struct {
	Event string `json:"event"`
	Actor *user  `json:"actor"`
	Label *label `json:"label"`
}

type review struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
	User  user   `json:"user"`
}

type issueComment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    user   `json:"user"`
}

type reviewComment struct {
	ID           int64  `json:"id"`
	InReplyTo    int64  `json:"in_reply_to_id"`
	ReviewID     int64  `json:"pull_request_review_id"`
	Path         string `json:"path"`
	Line         *int   `json:"line"`
	OriginalLine *int   `json:"original_line"`
	Body         string `json:"body"`
}

// workflowRun is a GitHub workflow run; the API returns its latest
// attempt (a rerun keeps the ID and raises RunAttempt). PullRequests are
// the pull requests of its head commit GitHub links it to (empty for a
// pull request from a fork and for some push runs).
type workflowRun struct {
	ID           int64     `json:"id"`
	WorkflowID   int64     `json:"workflow_id"`
	Name         string    `json:"name"`
	DisplayTitle string    `json:"display_title"`
	HeadSHA      string    `json:"head_sha"`
	HeadBranch   string    `json:"head_branch"`
	RunAttempt   int       `json:"run_attempt"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

// get sends an authenticated GET of an API path and returns the response
// without following redirects; the caller closes the body.
func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("github GET %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("github GET %s: %w", path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github GET %s: %w", path, err)
	}
	return resp, nil
}
