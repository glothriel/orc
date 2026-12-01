package events_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
)

func TestMatches(t *testing.T) {
	human := core.Event{Type: "pr.comment_added", Subject: "github:org/api#3", Actor: core.Actor{Login: "alice"},
		Data: map[string]any{"pr": "org/api#3", "number": 3, "label": "agent"}}
	bot := human
	bot.Actor = core.Actor{Login: "my-bot", Bot: true}
	for _, tc := range []struct {
		name  string
		match map[string]any
		ev    core.Event
		want  bool
	}{
		{"empty", nil, human, true},
		{"humans accepts human", map[string]any{"author": "humans"}, human, true},
		{"humans rejects bot", map[string]any{"author": "humans"}, bot, false},
		{"author login", map[string]any{"author": "my-bot"}, bot, true},
		{"author login mismatch", map[string]any{"author": "bob"}, human, false},
		{"subject", map[string]any{"subject": "github:org/api#3"}, human, true},
		{"subject mismatch", map[string]any{"subject": "github:org/api#4"}, human, false},
		{"data", map[string]any{"pr": "org/api#3", "label": "agent"}, human, true},
		{"number vs float", map[string]any{"number": 3.0}, human, true},
		{"data mismatch", map[string]any{"label": "other"}, human, false},
		{"missing key", map[string]any{"nope": "x"}, human, false},
		{"list any", map[string]any{"label": []any{"x", "agent"}}, human, true},
		{"list none", map[string]any{"label": []any{"x", "y"}}, human, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, events.Matches(tc.match, tc.ev))
		})
	}
}

func TestAccepts(t *testing.T) {
	sub := core.Subscription{ID: "i/w/1", Types: []string{"a", "b"}, Since: t0, Match: map[string]any{"author": "humans"}}
	e := core.Event{Type: "b", At: t0}
	require.True(t, events.Accepts(sub, e))
	e.At = t0.Add(-time.Second)
	require.False(t, events.Accepts(sub, e), "events before Since do not match")
	e.At, e.Type = t0, "c"
	require.False(t, events.Accepts(sub, e))
	e.Type, e.Actor.Bot = "a", true
	require.False(t, events.Accepts(sub, e))
}
