// Package slack is the Slack integration: a Web API client, the event
// source (webhooks) and differ for threads, and the subject links of
// threads.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"orc/internal/core"
)

// SourceName is the name of the source and EntityRef.Source.
const SourceName = "slack"

// DefaultAPIURL is the Slack Web API.
const DefaultAPIURL = "https://slack.com/api"

// Resolve resolves a secret ref to its value.
type Resolve func(ctx context.Context, ref string) (string, error)

// Config configures the integration (orc.yaml slack section). BotToken and
// SigningSecret are refs, resolved by Resolve when used. Empty Channels
// (ids) and Users (e-mails) allow all.
type Config struct {
	APIURL        string
	BotToken      string
	SigningSecret string
	Resolve       Resolve
	Channels      []string
	Users         []string
}

// Client is a minimal Slack Web API client (bearer bot token).
type Client struct {
	base, tokenRef string
	resolve        Resolve
	http           *http.Client

	mu     sync.Mutex
	botID  string
	emails map[string]string
}

// NewClient returns a client of the API at apiURL (default DefaultAPIURL).
// botTokenRef is resolved with resolve for every request.
func NewClient(apiURL, botTokenRef string, resolve Resolve, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	return &Client{base: strings.TrimRight(apiURL, "/"), tokenRef: botTokenRef, resolve: resolve, http: hc, emails: map[string]string{}}
}

// APIError is an ok:false answer of the API (or a non-2xx status).
type APIError struct {
	Method string
	Status int
	Code   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("slack %s: %d %s", e.Method, e.Status, e.Code)
}

func (c *Client) do(ctx context.Context, httpMethod, method string, params url.Values, in, out any) error {
	token, err := c.resolve(ctx, c.tokenRef)
	if err != nil {
		return fmt.Errorf("slack %s: plugins.slack.bot_token: %w", method, err)
	}
	path := "/" + method
	if len(params) > 0 {
		path += "?" + params.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("slack %s: encode: %w", method, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, httpMethod, c.base+path, body)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("slack %s: read: %w", method, err)
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &env)
	if resp.StatusCode/100 != 2 || !env.OK {
		ae := &APIError{Method: method, Status: resp.StatusCode, Code: env.Error}
		switch env.Error {
		case "invalid_auth", "token_revoked":
			return fmt.Errorf("%w: %w", ae, core.ErrUnauthorized)
		case "channel_not_found", "thread_not_found", "message_not_found":
			return fmt.Errorf("%w: %w", ae, core.ErrNotFound)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%w: %w", ae, core.ErrUnauthorized)
		}
		return ae
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("slack %s: decode: %w", method, err)
	}
	return nil
}

// metadata is Slack message metadata.
type metadata struct {
	EventType    string         `json:"event_type"`
	EventPayload map[string]any `json:"event_payload"`
}

// message is a message of conversations.replies.
type message struct {
	TS       string    `json:"ts"`
	ThreadTS string    `json:"thread_ts"`
	User     string    `json:"user"`
	BotID    string    `json:"bot_id"`
	Subtype  string    `json:"subtype"`
	Text     string    `json:"text"`
	Metadata *metadata `json:"metadata"`
}

// botUserID returns the user id of the bot (auth.test, read once).
func (c *Client) botUserID(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.botID != "" {
		return c.botID, nil
	}
	var res struct {
		UserID string `json:"user_id"`
	}
	if err := c.do(ctx, http.MethodPost, "auth.test", nil, nil, &res); err != nil {
		return "", err
	}
	c.botID = res.UserID
	return c.botID, nil
}

// replies lists every message of a thread, the root first.
func (c *Client) replies(ctx context.Context, channel, threadTS string) ([]message, error) {
	var all []message
	cursor := ""
	for {
		q := url.Values{"channel": {channel}, "ts": {threadTS}, "limit": {"200"}, "include_all_metadata": {"true"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Messages []message `json:"messages"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.do(ctx, http.MethodGet, "conversations.replies", q, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Messages...)
		if res.Meta.NextCursor == "" || len(res.Messages) == 0 {
			return all, nil
		}
		cursor = res.Meta.NextCursor
	}
}

// email returns the e-mail of a user (cached); "" when the user has none.
func (c *Client) email(ctx context.Context, user string) (string, error) {
	c.mu.Lock()
	e, ok := c.emails[user]
	c.mu.Unlock()
	if ok {
		return e, nil
	}
	var res struct {
		User struct {
			Profile struct {
				Email string `json:"email"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := c.do(ctx, http.MethodGet, "users.info", url.Values{"user": {user}}, nil, &res); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Code == "user_not_found" {
			return "", nil
		}
		return "", err
	}
	c.mu.Lock()
	c.emails[user] = res.User.Profile.Email
	c.mu.Unlock()
	return res.User.Profile.Email, nil
}

// postMessage posts text into a thread, or into the channel when threadTS
// is empty; meta may be nil. It returns the ts
// of the new message.
func (c *Client) postMessage(ctx context.Context, channel, threadTS, text string, meta *metadata) (string, error) {
	in := map[string]any{"channel": channel, "text": text}
	if threadTS != "" {
		in["thread_ts"] = threadTS
	}
	if meta != nil {
		in["metadata"] = meta
	}
	var res struct {
		TS string `json:"ts"`
	}
	if err := c.do(ctx, http.MethodPost, "chat.postMessage", nil, in, &res); err != nil {
		return "", err
	}
	return res.TS, nil
}

// history lists the top-level messages of a channel with their metadata,
// newest first, over at most historyPages pages.
func (c *Client) history(ctx context.Context, channel string) ([]message, error) {
	var all []message
	cursor := ""
	for range historyPages {
		q := url.Values{"channel": {channel}, "limit": {"200"}, "include_all_metadata": {"true"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Messages []message `json:"messages"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.do(ctx, http.MethodGet, "conversations.history", q, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Messages...)
		if res.Meta.NextCursor == "" || len(res.Messages) == 0 {
			break
		}
		cursor = res.Meta.NextCursor
	}
	return all, nil
}

const historyPages = 5
