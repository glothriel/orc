package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// Resolve resolves a secret ref to its value.
type Resolve func(ctx context.Context, ref string) (string, error)

// Config configures the integration (plugins.discord). BotToken is a ref,
// resolved by Resolve when used. Empty Channels and Users (ids) allow all.
type Config struct {
	APIURL   string
	BotToken string
	Resolve  Resolve
	Guilds   []string
	Channels []string
	Users    []string
}

// maxRateLimitRetries is how often a 429 is retried.
const maxRateLimitRetries = 3

// Discord channel types used by orc.
const (
	ChannelText         = 0
	ChannelAnnouncement = 5
	ChannelNewsThread   = 10
	ChannelPublicThread = 11
	ChannelPrivThread   = 12
)

// ErrCodeThreadExists is Discord's error code for a message that has a
// thread already.
const ErrCodeThreadExists = 160004

// Client is a minimal Discord REST client (bot token).
type Client struct {
	base, tokenRef string
	resolve        Resolve
	http           *http.Client
	clock          core.Clock
}

// NewClient returns a client of the API at apiURL (default DefaultAPIURL).
// botTokenRef is resolved with resolve for every request; a 429 waits on clock.
func NewClient(apiURL, botTokenRef string, resolve Resolve, clock core.Clock, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	return &Client{base: strings.TrimRight(apiURL, "/"), tokenRef: botTokenRef, resolve: resolve, http: hc, clock: clock}
}

// APIError is a non-2xx answer of the API.
type APIError struct {
	Method string
	Path   string
	Status int
	// Code is Discord's error code (0 when the body has none).
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("discord %s %s: %d code %d %s", e.Method, e.Path, e.Status, e.Code, e.Message)
}

// body is a request body with its content type.
type body struct {
	data        []byte
	contentType string
}

func jsonBody(in any) (*body, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("discord: encode: %w", err)
	}
	return &body{data: b, contentType: "application/json"}, nil
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, in *body, out any) error {
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	for attempt := 0; ; attempt++ {
		status, header, b, err := c.send(ctx, method, path, in)
		if err != nil {
			return err
		}
		if status == http.StatusTooManyRequests && attempt < maxRateLimitRetries {
			select {
			case <-ctx.Done():
				return fmt.Errorf("discord %s %s: %w", method, path, ctx.Err())
			case <-c.clock.After(retryAfter(header, b)):
			}
			continue
		}
		if status/100 != 2 {
			var e struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(b, &e)
			ae := &APIError{Method: method, Path: path, Status: status, Code: e.Code, Message: e.Message}
			switch status {
			case http.StatusUnauthorized:
				return fmt.Errorf("%w: %w", ae, core.ErrUnauthorized)
			case http.StatusNotFound:
				return fmt.Errorf("%w: %w", ae, core.ErrNotFound)
			}
			return ae
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("discord %s %s: decode: %w", method, path, err)
		}
		return nil
	}
}

func (c *Client) send(ctx context.Context, method, path string, in *body) (int, http.Header, []byte, error) {
	token, err := c.resolve(ctx, c.tokenRef)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("discord %s %s: plugins.discord.bot_token: %w", method, path, err)
	}
	var rd io.Reader
	if in != nil {
		rd = bytes.NewReader(in.data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("discord %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bot "+token)
	if in != nil {
		req.Header.Set("Content-Type", in.contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("discord %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("discord %s %s: read: %w", method, path, err)
	}
	return resp.StatusCode, resp.Header, b, nil
}

// retryAfter is the wait of a 429: retry_after of the body (seconds, may be
// fractional), else the Retry-After header, else one second.
func retryAfter(h http.Header, b []byte) time.Duration {
	var e struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if json.Unmarshal(b, &e) == nil && e.RetryAfter > 0 {
		return time.Duration(e.RetryAfter * float64(time.Second))
	}
	if s, err := strconv.ParseFloat(h.Get("Retry-After"), 64); err == nil && s > 0 {
		return time.Duration(s * float64(time.Second))
	}
	return time.Second
}

// User is a Discord user.
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

// Channel is a Discord channel or thread.
type Channel struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	GuildID  string `json:"guild_id"`
	ParentID string `json:"parent_id"`
	Name     string `json:"name"`
}

// IsThread reports whether the channel is a thread.
func (ch Channel) IsThread() bool {
	return ch.Type == ChannelNewsThread || ch.Type == ChannelPublicThread || ch.Type == ChannelPrivThread
}

// Attachment is a file of a message.
type Attachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}

// Message is a Discord message.
type Message struct {
	ID          string       `json:"id"`
	ChannelID   string       `json:"channel_id"`
	Author      User         `json:"author"`
	Content     string       `json:"content"`
	Timestamp   time.Time    `json:"timestamp"`
	Mentions    []User       `json:"mentions"`
	Attachments []Attachment `json:"attachments"`
}

// MentionsUser reports whether the message mentions the user.
func (m Message) MentionsUser(id string) bool {
	for _, u := range m.Mentions {
		if u.ID == id {
			return true
		}
	}
	return false
}

// BotUser returns the user of the bot token.
func (c *Client) BotUser(ctx context.Context) (User, error) {
	var u User
	err := c.do(ctx, http.MethodGet, "/users/@me", nil, nil, &u)
	return u, err
}

// Channel returns a channel or thread.
func (c *Client) Channel(ctx context.Context, id string) (Channel, error) {
	var ch Channel
	err := c.do(ctx, http.MethodGet, "/channels/"+url.PathEscape(id), nil, nil, &ch)
	return ch, err
}

// ActiveThreads lists the active threads of a guild.
func (c *Client) ActiveThreads(ctx context.Context, guild string) ([]Channel, error) {
	var res struct {
		Threads []Channel `json:"threads"`
	}
	if err := c.do(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guild)+"/threads/active", nil, nil, &res); err != nil {
		return nil, err
	}
	return res.Threads, nil
}

// GuildChannels lists the channels of a guild.
func (c *Client) GuildChannels(ctx context.Context, guild string) ([]Channel, error) {
	var res []Channel
	if err := c.do(ctx, http.MethodGet, "/guilds/"+url.PathEscape(guild)+"/channels", nil, nil, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// Messages lists up to limit (1..100) messages of a channel or thread,
// newest first, older than the message before (all when empty).
func (c *Client) Messages(ctx context.Context, channel, before string, limit int) ([]Message, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if before != "" {
		q.Set("before", before)
	}
	var res []Message
	if err := c.do(ctx, http.MethodGet, "/channels/"+url.PathEscape(channel)+"/messages", q, nil, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// Message returns one message.
func (c *Client) Message(ctx context.Context, channel, id string) (Message, error) {
	var m Message
	err := c.do(ctx, http.MethodGet, "/channels/"+url.PathEscape(channel)+"/messages/"+url.PathEscape(id), nil, nil, &m)
	return m, err
}

// PostMessage posts text into a channel or thread.
func (c *Client) PostMessage(ctx context.Context, channel, text string) (Message, error) {
	in, err := jsonBody(map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}})
	if err != nil {
		return Message{}, err
	}
	var m Message
	err = c.do(ctx, http.MethodPost, "/channels/"+url.PathEscape(channel)+"/messages", nil, in, &m)
	return m, err
}

// PostFile posts text with one file attachment into a channel or thread.
func (c *Client) PostFile(ctx context.Context, channel, text, filename string, data []byte) (Message, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	payload, err := json.Marshal(map[string]any{
		"content":          text,
		"allowed_mentions": map[string]any{"parse": []string{}},
		"attachments":      []map[string]any{{"id": 0, "filename": filename}},
	})
	if err != nil {
		return Message{}, fmt.Errorf("discord: multipart: %w", err)
	}
	pj, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="payload_json"`}, "Content-Type": {"application/json"}})
	if err != nil {
		return Message{}, fmt.Errorf("discord: multipart: %w", err)
	}
	_, _ = pj.Write(payload)
	fp, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="files[0]"; filename=%q`, filename)},
		"Content-Type":        {"text/markdown"},
	})
	if err != nil {
		return Message{}, fmt.Errorf("discord: multipart: %w", err)
	}
	_, _ = fp.Write(data)
	if err := w.Close(); err != nil {
		return Message{}, fmt.Errorf("discord: multipart: %w", err)
	}
	var m Message
	err = c.do(ctx, http.MethodPost, "/channels/"+url.PathEscape(channel)+"/messages", nil,
		&body{data: buf.Bytes(), contentType: w.FormDataContentType()}, &m)
	return m, err
}

// StartThread opens a public thread named name on a message. The thread has
// the ID of the message.
func (c *Client) StartThread(ctx context.Context, channel, message, name string) (Channel, error) {
	in, err := jsonBody(map[string]any{"name": name})
	if err != nil {
		return Channel{}, err
	}
	var ch Channel
	err = c.do(ctx, http.MethodPost, "/channels/"+url.PathEscape(channel)+"/messages/"+url.PathEscape(message)+"/threads", nil, in, &ch)
	return ch, err
}

// GatewayURL returns the URL of the Discord Gateway.
func (c *Client) GatewayURL(ctx context.Context) (string, error) {
	var res struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodGet, "/gateway/bot", nil, nil, &res); err != nil {
		return "", err
	}
	return res.URL, nil
}

// ErrCodeUnknownEmoji is Discord's error code for a reaction that is not on
// the message.
const ErrCodeUnknownEmoji = 10014

// reactionPath is the path of the reaction of the bot with emoji (unicode or
// name:id) on a message.
func reactionPath(channel, message, emoji string) string {
	return "/channels/" + url.PathEscape(channel) + "/messages/" + url.PathEscape(message) + "/reactions/" + url.PathEscape(emoji) + "/@me"
}

// AddReaction adds the reaction of the bot with emoji to a message; adding
// one that is there already succeeds.
func (c *Client) AddReaction(ctx context.Context, channel, message, emoji string) error {
	return c.do(ctx, http.MethodPut, reactionPath(channel, message, emoji), nil, nil, nil)
}

// RemoveReaction removes the reaction of the bot with emoji from a message;
// one that is not there (Unknown Emoji) counts as removed.
func (c *Client) RemoveReaction(ctx context.Context, channel, message, emoji string) error {
	err := c.do(ctx, http.MethodDelete, reactionPath(channel, message, emoji), nil, nil, nil)
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == ErrCodeUnknownEmoji {
		return nil
	}
	return err
}
