package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"orc/internal/core"
)

// KindThread is the kind of the entity references of threads.
const KindThread = "thread"

// maxFetchPages bounds the pages of messages read for one thread.
const maxFetchPages = 50

const pageSize = 100

type threadMessage struct {
	ID   string `json:"id"`
	TS   string `json:"ts"`
	User string `json:"user"`
	Text string `json:"text"`
	Bot  bool   `json:"bot"`
}

type threadState struct {
	Guild     string          `json:"guild"`
	Thread    string          `json:"thread"`
	BotUserID string          `json:"bot_user_id"`
	Messages  []threadMessage `json:"messages"`
}

// Source is the Discord core.Source of threads: the Discord Gateway listener
// enqueues them, and the poll refetches the ones that waiting workflow runs
// name.
type Source struct {
	c     *Client
	cfg   Config
	clock core.Clock
}

// NewSource returns the source.
func NewSource(c *Client, cfg Config, clock core.Clock) *Source {
	return &Source{c: c, cfg: cfg, clock: clock}
}

// Changed returns nothing: only the subscribed threads are polled.
func (s *Source) Changed(_ context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	return nil, since, nil
}

// Subscribed returns the threads that the discord.* filters of the
// subscriptions name with a string subject match, each once, in order of
// first appearance, in a guild of the configuration.
func (s *Source) Subscribed(subs []core.Subscription) []core.EntityRef {
	var refs []core.EntityRef
	seen := map[string]bool{}
	for _, sub := range subs {
		for _, f := range sub.Events {
			if !strings.HasPrefix(f.Type, SourceName+".") {
				continue
			}
			subject, ok := f.Match["subject"].(string)
			if !ok {
				continue
			}
			guild, thread, err := ParseThread(subject)
			if err != nil || !s.guildAllowed(guild) {
				continue
			}
			key := FormatNodeKey(guild, thread)
			if seen[key] {
				continue
			}
			seen[key] = true
			refs = append(refs, core.EntityRef{Source: SourceName, Kind: KindThread, ID: key})
		}
	}
	return refs
}

func (s *Source) guildAllowed(guild string) bool {
	return slices.Contains(s.cfg.Guilds, guild)
}

// Webhook returns an error: Discord sends no webhooks to orc.
func (s *Source) Webhook(context.Context, map[string][]string, []byte) ([]core.EntityRef, error) {
	return nil, errors.New("discord has no webhook: threads arrive through the Discord Gateway")
}

// Fetch reads the starter message of the parent channel and the messages of
// a thread, in time order, skipping those without content. A message of the
// bot (its user, or any bot) is a bot's.
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	taken := s.clock.Now()
	guild, thread, err := ParseThread(ref.ID)
	if err != nil || !s.guildAllowed(guild) {
		return core.EntitySnapshot{}, fmt.Errorf("discord thread %q: %w", ref.ID, core.ErrNotFound)
	}
	bot, err := s.c.BotUser(ctx)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	ch, err := s.c.Channel(ctx, thread)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	if !ch.IsThread() || (ch.GuildID != "" && ch.GuildID != guild) {
		return core.EntitySnapshot{}, fmt.Errorf("discord thread %q: %w", ref.ID, core.ErrNotFound)
	}
	var msgs []Message
	if ch.ParentID != "" {
		// a thread started from a message has the ID of that message
		m, err := s.c.Message(ctx, ch.ParentID, thread)
		switch {
		case err == nil:
			msgs = append(msgs, m)
		case !errors.Is(err, core.ErrNotFound):
			return core.EntitySnapshot{}, err
		}
	}
	before := ""
	var inThread []Message
	for range maxFetchPages {
		page, err := s.c.Messages(ctx, thread, before, pageSize)
		if err != nil {
			return core.EntitySnapshot{}, err
		}
		inThread = append(inThread, page...)
		if len(page) < pageSize {
			break
		}
		before = page[len(page)-1].ID
	}
	slices.Reverse(inThread)
	msgs = append(msgs, inThread...)
	slices.SortStableFunc(msgs, func(a, b Message) int { return compareIDs(a.ID, b.ID) })

	st := threadState{Guild: guild, Thread: thread, BotUserID: bot.ID, Messages: []threadMessage{}}
	for i, m := range msgs {
		if m.Content == "" || (i > 0 && msgs[i-1].ID == m.ID) {
			continue
		}
		st.Messages = append(st.Messages, threadMessage{
			ID: m.ID, TS: m.Timestamp.UTC().Format(time.RFC3339Nano), User: m.Author.ID, Text: m.Content,
			Bot: m.Author.Bot || m.Author.ID == bot.ID,
		})
	}
	data, err := convert[map[string]any](st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: taken}, nil
}

// compareIDs orders snowflakes, which grow with time.
func compareIDs(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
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
