// Package jira is the Jira Cloud integration: a REST client, the event
// source (poller and webhooks) and differ for issues, and the comment
// boundary of the jira.comment node.
package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"orc/internal/core"
)

// SourceName is the name of the source and EntityRef.Source.
const SourceName = "jira"

// Config configures the integration (orc.yaml jira section with the
// secrets resolved).
type Config struct {
	BaseURL      string
	BotAccountID string
	// WebhookToken is a fixed token; WebhookTokenFunc, when set, takes
	// precedence and is called per webhook.
	WebhookToken     string
	WebhookTokenFunc func(ctx context.Context) (string, error)
	JQL              string
}

// Client is a minimal Jira Cloud REST client (basic auth email:token).
type Client struct {
	base  string
	creds func(ctx context.Context) (email, token string, err error)
	http  *http.Client
	// access, when set, is checked before a search.
	access *access
}

// setAccess makes searches check the credentials and the visibility of
// the projects first.
func (c *Client) setAccess(a *access) {
	a.c = c
	c.access = a
}

// search posts a search/jql request after the access check, if any.
func (c *Client) search(ctx context.Context, req, out any) error {
	if c.access != nil {
		if err := c.access.check(ctx); err != nil {
			return err
		}
	}
	return c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", req, out)
}

// NewClient returns a client of the site at baseURL.
func NewClient(baseURL, email, token string, hc *http.Client) *Client {
	return NewClientFunc(baseURL, func(context.Context) (string, string, error) { return email, token, nil }, hc)
}

// NewClientFunc returns a client that reads the credentials for each request.
func NewClientFunc(baseURL string, creds func(ctx context.Context) (email, token string, err error), hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), creds: creds, http: hc}
}

// scopeMismatch is the message of the Atlassian API gateway for a token
// without the scope of the call.
const scopeMismatch = "scope does not match"

// StatusError is a non-2xx answer of the API.
type StatusError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("jira %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("jira %s %s: encode: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("jira %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	email, token, err := c.creds(ctx)
	if err != nil {
		return fmt.Errorf("jira %s %s: %w", method, path, err)
	}
	req.SetBasicAuth(email, token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("jira %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("jira %s %s: read: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		var msg struct {
			ErrorMessages []string `json:"errorMessages"`
			Message       string   `json:"message"`
		}
		_ = json.Unmarshal(b, &msg)
		se := &StatusError{Method: method, Path: path, Status: resp.StatusCode, Message: strings.Join(msg.ErrorMessages, "; ")}
		if resp.StatusCode == http.StatusUnauthorized && strings.Contains(msg.Message, scopeMismatch) {
			return fmt.Errorf("jira %s %s: the token lacks a scope this call needs (%s): %w", method, path, msg.Message, core.ErrUnauthorized)
		}
		if se.Message == "" {
			se.Message = msg.Message
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %w", se, core.ErrNotFound)
		case http.StatusUnauthorized:
			return fmt.Errorf("%w: %w", se, core.ErrUnauthorized)
		}
		return se
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("jira %s %s: decode: %w", method, path, err)
	}
	return nil
}

type account struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
}

type apiComment struct {
	ID     string  `json:"id"`
	Author account `json:"author"`
	Body   any     `json:"body"`
}

type commentPage struct {
	StartAt    int          `json:"startAt"`
	MaxResults int          `json:"maxResults"`
	Total      int          `json:"total"`
	Comments   []apiComment `json:"comments"`
}

// comments lists every comment of an issue.
func (c *Client) comments(ctx context.Context, key string) ([]apiComment, error) {
	var all []apiComment
	for {
		path := fmt.Sprintf("/rest/api/3/issue/%s/comment?startAt=%d&maxResults=100", key, len(all))
		var page commentPage
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Comments...)
		if len(page.Comments) == 0 || len(all) >= page.Total {
			return all, nil
		}
	}
}
