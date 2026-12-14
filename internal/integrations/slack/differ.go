package slack

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// Event types of threads.
const (
	EventThreadStarted      = "slack.thread_started"
	EventThreadMessageAdded = "slack.thread_message_added"
)

// firstReadWindow is how old a message may be on the first read of a
// thread and still emit events; older ones are a baseline.
const firstReadWindow = 10 * time.Minute

// Differ computes thread events from two snapshots.
type Differ struct{ users map[string]bool }

// NewDiffer returns the differ; cfg.Users restricts the senders.
func NewDiffer(cfg Config) *Differ {
	d := &Differ{}
	if len(cfg.Users) > 0 {
		d.users = map[string]bool{}
		for _, u := range cfg.Users {
			d.users[strings.ToLower(u)] = true
		}
	}
	return d
}

func (d *Differ) allowed(m threadMessage) bool {
	return d.users == nil || (m.Email != "" && d.users[strings.ToLower(m.Email)])
}

// tsTime parses a Slack ts ("seconds.micro").
func tsTime(ts string) time.Time {
	f, err := strconv.ParseFloat(ts, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, int64(f*1e9))
}

// Diff returns the events between prev (nil on the first read) and cur:
// a slack.thread_message_added per new message, and a slack.thread_started
// for the first message mentioning the bot when no earlier one did.
func (d *Differ) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	c, err := convert[threadState](cur.Data)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	if prev != nil {
		p, err := convert[threadState](prev.Data)
		if err != nil {
			return nil, err
		}
		for _, m := range p.Messages {
			known[m.TS] = true
		}
	}
	fresh := func(m threadMessage) bool {
		if prev != nil {
			return !known[m.TS]
		}
		return !tsTime(m.TS).Before(cur.TakenAt.Add(-firstReadWindow))
	}
	subject := fmt.Sprintf("%s:%s:%s", SourceName, c.Channel, c.ThreadTS)
	mention := "<@" + c.BotUserID + ">"
	newEvent := func(typ string, m threadMessage, extra map[string]any) core.Event {
		login := m.Email
		if login == "" {
			login = m.User
		}
		data := map[string]any{"channel": c.Channel, "thread_ts": c.ThreadTS, "ts": m.TS, "text": m.Text, "user": m.User, "email": m.Email}
		for k, v := range extra {
			data[k] = v
		}
		return core.Event{Type: typ, Subject: subject, Data: data, At: cur.TakenAt, Actor: core.Actor{Login: login, Bot: m.Bot},
			DedupeKey: fmt.Sprintf("%s:%s:%s", subject, typ, m.TS)}
	}
	started := false
	var out []core.Event
	history := []any{}
	for _, m := range c.Messages {
		if !d.allowed(m) {
			continue
		}
		if !started && !m.Bot && c.BotUserID != "" && strings.Contains(m.Text, mention) {
			started = true
			if fresh(m) {
				out = append(out, newEvent(EventThreadStarted, m, map[string]any{"history": history}))
			}
		}
		if fresh(m) {
			out = append(out, newEvent(EventThreadMessageAdded, m, nil))
		}
		if !started {
			history = append(history, map[string]any{"ts": m.TS, "user": m.User, "email": m.Email, "text": m.Text, "bot": m.Bot})
		}
	}
	return out, nil
}

// eventTypes are the event types the differ emits.
func eventTypes() []string {
	return []string{EventThreadStarted, EventThreadMessageAdded}
}
