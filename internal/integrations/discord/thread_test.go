package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	sysmem "orc/internal/sys/memory"
)

const (
	testBot    = "900"
	testGuild  = "100"
	testThread = "300"
)

func t0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func msg(id int, user string, bot bool, text string, at time.Time) map[string]any {
	return map[string]any{"id": strconv.Itoa(id), "channel_id": testThread, "content": text,
		"timestamp": at.Format(time.RFC3339Nano), "author": map[string]any{"id": user, "bot": bot}}
}

// fakeAPI serves a thread 300 of guild 100, started from message 300 of channel 200.
func fakeAPI(t *testing.T, starter map[string]any, inThread []map[string]any, pages *int) *Client {
	t.Helper()
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": testBot, "bot": true})
		case "/channels/300":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": testThread, "type": ChannelPublicThread, "guild_id": testGuild, "parent_id": "200"})
		case "/channels/200/messages/300":
			if starter == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Unknown Message","code":10008}`))
				return
			}
			_ = json.NewEncoder(w).Encode(starter)
		case "/channels/300/messages":
			if pages != nil {
				*pages++
			}
			// newest first, paged by before
			var out []map[string]any
			before := r.URL.Query().Get("before")
			for i := len(inThread) - 1; i >= 0; i-- {
				if before != "" && inThread[i]["id"].(string) >= before && len(inThread[i]["id"].(string)) >= len(before) {
					continue
				}
				out = append(out, inThread[i])
				if limit, _ := strconv.Atoi(r.URL.Query().Get("limit")); len(out) == limit {
					break
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			http.NotFound(w, r)
		}
	})
	return c
}

func newSource(c *Client, users ...string) *Source {
	return NewSource(c, Config{Guilds: []string{testGuild}, Users: users}, sysmem.NewClock(t0()))
}

func TestFetch(t *testing.T) {
	at := t0().Add(-time.Minute)
	c := fakeAPI(t, msg(300, "u1", false, "<@900> hi", at), []map[string]any{
		msg(301, testBot, true, "hello", at),
		msg(302, "u1", false, "", at), // attachment only
		msg(303, "u2", true, "other bot", at),
	}, nil)
	snap, err := newSource(c).Fetch(context.Background(), core.EntityRef{Source: SourceName, Kind: KindThread, ID: "100:300"})
	require.NoError(t, err)
	st, err := convert[threadState](snap.Data)
	require.NoError(t, err)
	require.Equal(t, testBot, st.BotUserID)
	require.Equal(t, []threadMessage{
		{ID: "300", TS: at.Format(time.RFC3339Nano), User: "u1", Text: "<@900> hi"},
		{ID: "301", TS: at.Format(time.RFC3339Nano), User: testBot, Text: "hello", Bot: true},
		{ID: "303", TS: at.Format(time.RFC3339Nano), User: "u2", Text: "other bot", Bot: true},
	}, st.Messages)
	require.Equal(t, t0(), snap.TakenAt)
}

func TestFetchPagesAndMissingStarter(t *testing.T) {
	at := t0()
	var in []map[string]any
	for i := 0; i < 150; i++ {
		in = append(in, msg(1000+i, "u1", false, fmt.Sprintf("m%d", i), at))
	}
	pages := 0
	c := fakeAPI(t, nil, in, &pages)
	snap, err := newSource(c).Fetch(context.Background(), core.EntityRef{ID: "discord:100:300"})
	require.NoError(t, err)
	st, err := convert[threadState](snap.Data)
	require.NoError(t, err)
	require.Len(t, st.Messages, 150)
	require.Equal(t, "1000", st.Messages[0].ID)
	require.Equal(t, "1149", st.Messages[149].ID)
	require.Equal(t, 2, pages)
}

func TestFetchNotFound(t *testing.T) {
	s := newSource(fakeAPI(t, nil, nil, nil))
	for _, id := range []string{"", "300", "x:300", "100:", "100:300:1", "999:300"} {
		_, err := s.Fetch(context.Background(), core.EntityRef{ID: id})
		require.ErrorIs(t, err, core.ErrNotFound, id)
	}
}

func TestSubscribedAndRest(t *testing.T) {
	s := newSource(nil)
	subs := []core.Subscription{
		{Events: []core.EventFilter{
			{Type: EventThreadMessageAdded, Match: map[string]any{"subject": "discord:100:300"}},
			{Type: EventThreadStarted, Match: map[string]any{"subject": "discord:100:300"}},
			{Type: "slack.thread_message_added", Match: map[string]any{"subject": "discord:100:301"}},
			{Type: EventThreadMessageAdded, Match: map[string]any{"subject": "discord:999:5"}},
			{Type: EventThreadMessageAdded, Match: map[string]any{"subject": "discord:bad"}},
			{Type: EventThreadMessageAdded},
		}},
		{Events: []core.EventFilter{{Type: EventThreadMessageAdded, Match: map[string]any{"subject": "discord:100:302"}}}},
	}
	require.Equal(t, []core.EntityRef{
		{Source: SourceName, Kind: KindThread, ID: "100:300"},
		{Source: SourceName, Kind: KindThread, ID: "100:302"},
	}, s.Subscribed(subs))

	refs, cur, err := s.Changed(context.Background(), core.PollCursor{})
	require.NoError(t, err)
	require.Empty(t, refs)
	require.Equal(t, core.PollCursor{}, cur)

	_, err = s.Webhook(context.Background(), nil, nil)
	require.Error(t, err)
	require.Equal(t, []string{EventThreadStarted, EventThreadMessageAdded}, eventTypes())
}

func snapshot(t *testing.T, taken time.Time, msgs ...threadMessage) core.EntitySnapshot {
	t.Helper()
	data, err := convert[map[string]any](threadState{Guild: testGuild, Thread: testThread, BotUserID: testBot, Messages: msgs})
	require.NoError(t, err)
	return core.EntitySnapshot{Data: data, TakenAt: taken}
}

func tm(id, user, text string, bot bool, at time.Time) threadMessage {
	return threadMessage{ID: id, TS: at.Format(time.RFC3339Nano), User: user, Text: text, Bot: bot}
}

func types(evs []core.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func TestDiffFirstRead(t *testing.T) {
	now := t0()
	cur := snapshot(t, now,
		tm("1", "u0", "old", false, now.Add(-time.Hour)),
		tm("2", "u1", "<@900> help", false, now.Add(-time.Minute)),
		tm("3", testBot, "ok", true, now.Add(-30*time.Second)),
		tm("4", "u1", "<@900> again", false, now.Add(-10*time.Second)),
	)
	evs, err := NewDiffer(Config{}).Diff(nil, cur)
	require.NoError(t, err)
	require.Equal(t, []string{EventThreadStarted, EventThreadMessageAdded, EventThreadMessageAdded, EventThreadMessageAdded}, types(evs))
	st := evs[0]
	require.Equal(t, "discord:100:300", st.Subject)
	require.Equal(t, core.Actor{Login: "u1"}, st.Actor)
	hist := st.Data["history"].([]any)
	require.Len(t, hist, 1)
	require.Equal(t, "old", hist[0].(map[string]any)["text"])
	require.Equal(t, core.Actor{Login: testBot, Bot: true}, evs[2].Actor)
	require.Equal(t, "discord:100:300:discord.thread_started:2", st.DedupeKey)
}

func TestDiffIncrementalAndUsers(t *testing.T) {
	now := t0()
	m1 := tm("1", "u1", "<@!900> go", false, now.Add(-time.Hour))
	prev := snapshot(t, now.Add(-time.Hour), m1)
	cur := snapshot(t, now, m1, tm("2", "u2", "x", false, now), tm("3", "u1", "y", false, now))

	evs, err := NewDiffer(Config{}).Diff(&prev, cur)
	require.NoError(t, err)
	require.Equal(t, []string{EventThreadMessageAdded, EventThreadMessageAdded}, types(evs))

	evs, err = NewDiffer(Config{Users: []string{"u1"}}).Diff(&prev, cur)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "u1", evs[0].Actor.Login)

	// the bot's own mention never starts a thread; a filtered user cannot
	evs, err = NewDiffer(Config{Users: []string{"u9"}}).Diff(nil, snapshot(t, now, tm("5", "u1", "<@900>", false, now)))
	require.NoError(t, err)
	require.Empty(t, evs)
	evs, err = NewDiffer(Config{}).Diff(nil, snapshot(t, now, tm("5", testBot, "<@900>", true, now)))
	require.NoError(t, err)
	require.Equal(t, []string{EventThreadMessageAdded}, types(evs))
}

func TestSubjectLinks(t *testing.T) {
	l, ok := NewSubjectLinks().SubjectLink("discord:100:300")
	require.True(t, ok)
	require.Equal(t, core.Link{Label: "Discord thread", System: "discord", Kind: core.LinkKindThread, URL: "https://discord.com/channels/100/300"}, l)
	for _, s := range []string{"", "discord:100", "discord:100:", "discord:a:b", "slack:100:300", "discord:100:300:1", "100:300", "discord:100:300/x"} {
		_, ok := NewSubjectLinks().SubjectLink(s)
		require.False(t, ok, s)
	}
}

func TestUIEntries(t *testing.T) {
	es := uiEntries()
	require.Len(t, es, 1)
	require.Equal(t, "discord", es[0].System)
	require.Equal(t, "thread", es[0].Kind)
	require.NotEmpty(t, es[0].Icon)
}

func TestFetchPropagatesUnauthorized(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	_, err := newSource(c).Fetch(context.Background(), core.EntityRef{ID: "100:300"})
	require.True(t, errors.Is(err, core.ErrUnauthorized))
}
