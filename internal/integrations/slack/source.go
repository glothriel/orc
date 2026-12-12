package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// maxSkew is the greatest age of a webhook timestamp.
const maxSkew = 5 * time.Minute

type threadMessage struct {
	TS    string `json:"ts"`
	User  string `json:"user"`
	Email string `json:"email"`
	Text  string `json:"text"`
	Bot   bool   `json:"bot"`
}

type threadState struct {
	Channel   string          `json:"channel"`
	ThreadTS  string          `json:"thread_ts"`
	BotUserID string          `json:"bot_user_id"`
	Messages  []threadMessage `json:"messages"`
}

// Source is the Slack core.Source of threads, fed by webhooks only.
type Source struct {
	c     *Client
	cfg   Config
	clock core.Clock
}

// NewSource returns the source.
func NewSource(c *Client, cfg Config, clock core.Clock) *Source {
	return &Source{c: c, cfg: cfg, clock: clock}
}

// Changed returns nothing: Slack is not polled.
func (s *Source) Changed(_ context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	return nil, since, nil
}

// Subscribed returns nothing: Slack is not polled.
func (s *Source) Subscribed([]core.Subscription) []core.EntityRef { return nil }

func threadRef(channel, threadTS string) core.EntityRef {
	return core.EntityRef{Source: SourceName, Kind: "thread", ID: channel + ":" + threadTS}
}

func (s *Source) verify(ctx context.Context, headers map[string][]string, body []byte) error {
	h := http.Header(headers)
	sig, tsStr := h.Get("X-Slack-Signature"), h.Get("X-Slack-Request-Timestamp")
	secs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return fmt.Errorf("slack signature: %w", core.ErrUnauthorized)
	}
	signing, err := s.cfg.Resolve(ctx, s.cfg.SigningSecret)
	if err != nil {
		return fmt.Errorf("slack webhook: plugins.slack.signing_secret: %w", err)
	}
	if signing == "" {
		return fmt.Errorf("slack signature: %w", core.ErrUnauthorized)
	}
	if d := s.clock.Now().Sub(time.Unix(secs, 0)); d > maxSkew || d < -maxSkew {
		return fmt.Errorf("slack timestamp out of range: %w", core.ErrUnauthorized)
	}
	mac := hmac.New(sha256.New, []byte(signing))
	mac.Write([]byte("v0:" + tsStr + ":"))
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(sig)) {
		return fmt.Errorf("slack signature: %w", core.ErrUnauthorized)
	}
	return nil
}

// challengeTimeout bounds the secret resolve of Challenge, which has no context.
const challengeTimeout = 10 * time.Second

// Challenge answers the url_verification request of Slack with the
// challenge as plain text.
func (s *Source) Challenge(headers map[string][]string, body []byte) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), challengeTimeout)
	defer cancel()
	if err := s.verify(ctx, headers, body); err != nil {
		return nil, false, err
	}
	var p struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, false, fmt.Errorf("slack webhook: %w", err)
	}
	if p.Type != "url_verification" {
		return nil, false, nil
	}
	return []byte(p.Challenge), true, nil
}

// Webhook checks the signature and returns the thread of a message or
// app_mention event in an allowed channel.
func (s *Source) Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	if err := s.verify(ctx, headers, body); err != nil {
		return nil, err
	}
	var p struct {
		Type  string `json:"type"`
		Event struct {
			Type     string `json:"type"`
			Subtype  string `json:"subtype"`
			Channel  string `json:"channel"`
			Text     string `json:"text"`
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
		} `json:"event"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("slack webhook: %w", err)
	}
	ev := p.Event
	if p.Type != "event_callback" || ev.Channel == "" || ev.TS == "" || ev.Subtype != "" {
		return nil, nil
	}
	if ev.Type != "message" && ev.Type != "app_mention" {
		return nil, nil
	}
	if len(s.cfg.Channels) > 0 && !slices.Contains(s.cfg.Channels, ev.Channel) {
		return nil, nil
	}
	thread := ev.ThreadTS
	if thread == "" {
		thread = ev.TS
	}
	if ev.ThreadTS == "" || ev.ThreadTS == ev.TS {
		// the root of a thread: only a mention starts one
		if ev.Type != "app_mention" {
			bot, err := s.c.botUserID(ctx)
			if err != nil {
				return nil, err
			}
			if !strings.Contains(ev.Text, "<@"+bot+">") {
				return nil, nil
			}
		}
	}
	return []core.EntityRef{threadRef(ev.Channel, thread)}, nil
}

// Fetch reads the plain messages of a thread with the e-mail of each
// sender; a message of the bot (its user id or a bot_id) is a bot's.
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	taken := s.clock.Now()
	channel, ts, ok := strings.Cut(ref.ID, ":")
	if !ok || channel == "" || ts == "" {
		return core.EntitySnapshot{}, fmt.Errorf("slack thread %q: %w", ref.ID, core.ErrNotFound)
	}
	bot, err := s.c.botUserID(ctx)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	msgs, err := s.c.replies(ctx, channel, ts)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	st := threadState{Channel: channel, ThreadTS: ts, BotUserID: bot, Messages: []threadMessage{}}
	for _, m := range msgs {
		if m.Subtype != "" {
			continue
		}
		tm := threadMessage{TS: m.TS, User: m.User, Text: m.Text, Bot: m.BotID != "" || (m.User != "" && m.User == bot)}
		if !tm.Bot && m.User != "" {
			if tm.Email, err = s.c.email(ctx, m.User); err != nil {
				return core.EntitySnapshot{}, err
			}
		}
		st.Messages = append(st.Messages, tm)
	}
	data, err := convert[map[string]any](st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}

func convert[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	return out, nil
}
