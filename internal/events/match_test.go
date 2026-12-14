package events_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
)

func TestMatches(t *testing.T) {
	human := core.Event{Type: "github.pr_comment_added", Subject: "github:org/api#3", Actor: core.Actor{Login: "alice"},
		Data: map[string]any{"pr": "org/api#3", "number": 3, "label": "agent"}}
	bot := human
	bot.Actor = core.Actor{Login: "my-bot", Bot: true}
	untrusted := human
	untrusted.Actor = core.Actor{Login: "mallory", Untrusted: true}
	for _, tc := range []struct {
		name  string
		match map[string]any
		ev    core.Event
		want  bool
	}{
		{"empty", nil, human, true},
		{"humans accepts human", map[string]any{"author": "humans"}, human, true},
		{"humans rejects bot", map[string]any{"author": "humans"}, bot, false},
		{"humans rejects untrusted", map[string]any{"author": "humans"}, untrusted, false},
		{"author login matches untrusted", map[string]any{"author": "mallory"}, untrusted, true},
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
	sub := core.Subscription{ID: "i/w/1", WorkflowRunID: "i", Since: t0, Events: []core.EventFilter{
		{Type: "a", Match: map[string]any{"author": "humans"}},
		{Type: "b", Match: map[string]any{"pr": "org/api#1"}},
		{Type: "c"},
	}}
	e := core.Event{Type: "a", At: t0}
	require.True(t, events.Accepts(sub, e))
	e.At = t0.Add(-time.Second)
	require.False(t, events.Accepts(sub, e), "events before Since do not match")
	e.At, e.Type = t0, "x"
	require.False(t, events.Accepts(sub, e), "no filter of the type")
	e.Type, e.Actor.Bot = "a", true
	require.False(t, events.Accepts(sub, e), "the filter of a")

	// each type has its own match: b needs pr, c needs nothing
	require.False(t, events.Accepts(sub, core.Event{Type: "b", At: t0, Data: map[string]any{}}), "a missing key does not match")
	require.True(t, events.Accepts(sub, core.Event{Type: "b", At: t0, Data: map[string]any{"pr": "org/api#1"}}))
	require.True(t, events.Accepts(sub, core.Event{Type: "c", At: t0}))

	excl := sub
	excl.Exclude = []string{"k"}
	require.False(t, events.Accepts(excl, core.Event{Type: "c", At: t0, DedupeKey: "k"}), "already consumed")

	// a directed event reaches only its workflow run, whatever its type
	require.True(t, events.Accepts(sub, core.Event{Type: "c", At: t0, WorkflowRun: "i"}))
	require.False(t, events.Accepts(sub, core.Event{Type: "c", At: t0, WorkflowRun: "other"}))
}
