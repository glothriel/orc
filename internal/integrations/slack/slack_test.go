package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
	sysmem "orc/internal/sys/memory"
)

const (
	signingKey = "shh"
	botID      = "UBOT"
)

func t0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func ts(t time.Time, n int) string { return fmt.Sprintf("%d.%06d", t.Unix(), n) }

// api is a tiny Slack API server over fixed messages.
type api struct {
	mu        sync.Mutex
	msgs      []map[string]any
	emails    map[string]string
	userCalls int
	pageSize  int
	posted    map[string]any
	failAuth  bool
}

func (a *api) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		reply := func(v map[string]any) {
			v["ok"] = true
			_ = json.NewEncoder(w).Encode(v)
		}
		fail := func(code string) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": code}) }
		if a.failAuth || r.Header.Get("Authorization") != "Bearer tok" {
			fail("invalid_auth")
			return
		}
		switch r.URL.Path {
		case "/auth.test":
			reply(map[string]any{"user_id": botID})
		case "/users.info":
			a.userCalls++
			e, ok := a.emails[r.URL.Query().Get("user")]
			if !ok {
				fail("user_not_found")
				return
			}
			reply(map[string]any{"user": map[string]any{"profile": map[string]any{"email": e}}})
		case "/conversations.replies":
			if r.URL.Query().Get("channel") == "CX" {
				fail("channel_not_found")
				return
			}
			start := 0
			if c := r.URL.Query().Get("cursor"); c != "" {
				start, _ = strconv.Atoi(c)
			}
			end := min(start+a.pageSize, len(a.msgs))
			res := map[string]any{"messages": a.msgs[start:end]}
			if end < len(a.msgs) {
				res["response_metadata"] = map[string]any{"next_cursor": strconv.Itoa(end)}
			}
			reply(res)
		case "/chat.postMessage":
			_ = json.NewDecoder(r.Body).Decode(&a.posted)
			reply(map[string]any{"ts": "1.1"})
		default:
			http.NotFound(w, r)
		}
	})
}

func newAPI(t *testing.T) (*api, *Client) {
	t.Helper()
	a := &api{emails: map[string]string{"U1": "a@x.io", "U2": "b@x.io"}, pageSize: 100}
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	return a, NewClient(srv.URL, "env:TOK", testResolve, nil)
}

func sign(body []byte, at time.Time) map[string][]string {
	tsStr := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(signingKey))
	mac.Write([]byte("v0:" + tsStr + ":" + string(body)))
	return map[string][]string{"X-Slack-Signature": {"v0=" + hex.EncodeToString(mac.Sum(nil))}, "X-Slack-Request-Timestamp": {tsStr}}
}

func event(typ, channel, text, ts, threadTS, subtype string) []byte {
	b, _ := json.Marshal(map[string]any{"type": "event_callback", "event": map[string]any{
		"type": typ, "channel": channel, "text": text, "ts": ts, "thread_ts": threadTS, "subtype": subtype}})
	return b
}

func TestWebhook(t *testing.T) {
	_, c := newAPI(t)
	clock := sysmem.NewClock(t0())
	s := NewSource(c, Config{SigningSecret: "env:SIGN", Resolve: testResolve, Channels: []string{"C1"}}, clock)
	ctx := context.Background()
	hook := func(body []byte) ([]core.EntityRef, error) { return s.Webhook(ctx, sign(body, t0()), body) }
	ref := []core.EntityRef{{Source: "slack", Kind: "thread", ID: "C1:10.1"}}

	for name, tc := range map[string]struct {
		body []byte
		want []core.EntityRef
	}{
		"mention":            {event("app_mention", "C1", "<@UBOT> hi", "10.1", "", ""), ref},
		"mention in message": {event("message", "C1", "hey <@UBOT>", "10.1", "", ""), ref},
		"thread reply":       {event("message", "C1", "x", "11.1", "10.1", ""), ref},
		"top-level chat":     {event("message", "C1", "chatter", "10.1", "", ""), nil},
		"subtype":            {event("message", "C1", "<@UBOT>", "10.1", "", "message_changed"), nil},
		"other channel":      {event("app_mention", "C2", "<@UBOT>", "10.1", "", ""), nil},
		"other type":         {event("reaction_added", "C1", "", "10.1", "", ""), nil},
	} {
		got, err := hook(tc.body)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
	}

	body := event("message", "C1", "x", "11.1", "10.1", "")
	h := sign(body, t0())
	h["X-Slack-Signature"] = []string{"v0=00"}
	_, err := s.Webhook(ctx, h, body)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	_, err = s.Webhook(ctx, sign(body, t0().Add(-6*time.Minute)), body)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	_, err = s.Webhook(ctx, map[string][]string{}, body)
	require.ErrorIs(t, err, core.ErrUnauthorized)
}

func TestChallenge(t *testing.T) {
	_, c := newAPI(t)
	s := NewSource(c, Config{SigningSecret: "env:SIGN", Resolve: testResolve}, sysmem.NewClock(t0()))
	body := []byte(`{"type":"url_verification","challenge":"abc"}`)
	ans, ok, err := s.Challenge(sign(body, t0()), body)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "abc", string(ans))
	_, _, err = s.Challenge(map[string][]string{}, body)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	cb := event("message", "C1", "x", "1.1", "", "")
	_, ok, err = s.Challenge(sign(cb, t0()), cb)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestClientErrors(t *testing.T) {
	a, c := newAPI(t)
	_, err := c.replies(context.Background(), "CX", "1.1")
	require.ErrorIs(t, err, core.ErrNotFound)
	a.failAuth = true
	_, err = c.botUserID(context.Background())
	require.ErrorIs(t, err, core.ErrUnauthorized)
	a.failAuth = false
	id, err := c.postMessage(context.Background(), "C1", "1.1", "hi", &metadata{EventType: "orc", EventPayload: map[string]any{"k": "v"}})
	require.NoError(t, err)
	require.Equal(t, "1.1", id)
	require.Equal(t, "hi", a.posted["text"])
	require.Equal(t, "1.1", a.posted["thread_ts"])
	require.Contains(t, a.posted, "metadata")
}

func msg(ts, user, text string) map[string]any {
	return map[string]any{"ts": ts, "user": user, "text": text}
}

func TestFetch(t *testing.T) {
	a, c := newAPI(t)
	a.pageSize = 2
	a.msgs = []map[string]any{
		msg("10.1", "U1", "hello"),
		msg("11.1", "U1", "again"),
		msg("12.1", botID, "bot says"),
		{"ts": "13.1", "bot_id": "B1", "text": "other bot"},
		{"ts": "14.1", "user": "U1", "text": "edit", "subtype": "channel_join"},
		msg("15.1", "U9", "ghost"),
	}
	clock := sysmem.NewClock(t0())
	s := NewSource(c, Config{}, clock)
	snap, err := s.Fetch(context.Background(), core.EntityRef{Source: "slack", Kind: "thread", ID: "C1:10.1"})
	require.NoError(t, err)
	st, err := convert[threadState](snap.Data)
	require.NoError(t, err)
	require.Equal(t, t0(), snap.TakenAt)
	require.Equal(t, []threadMessage{
		{TS: "10.1", User: "U1", Email: "a@x.io", Text: "hello"},
		{TS: "11.1", User: "U1", Email: "a@x.io", Text: "again"},
		{TS: "12.1", User: botID, Text: "bot says", Bot: true},
		{TS: "13.1", Text: "other bot", Bot: true},
		{TS: "15.1", User: "U9", Text: "ghost"},
	}, st.Messages)
	require.Equal(t, botID, st.BotUserID)
	require.Equal(t, 2, a.userCalls, "U1 once and U9 once")
}

func snap(at time.Time, msgs ...threadMessage) core.EntitySnapshot {
	st := threadState{Channel: "C1", ThreadTS: "r", BotUserID: botID, Messages: msgs}
	d, _ := convert[map[string]any](st)
	return core.EntitySnapshot{Data: d, TakenAt: at}
}

func types(evs []core.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type+"@"+e.Data["ts"].(string))
	}
	return out
}

func TestDiffer(t *testing.T) {
	now := t0()
	m := func(n int, user, email, text string) threadMessage {
		return threadMessage{TS: ts(now, n), User: user, Email: email, Text: text}
	}
	root := m(1, "U1", "a@x.io", "context")
	ping := m(2, "U1", "a@x.io", "<@UBOT> do it")
	d := NewDiffer(Config{})

	evs, err := d.Diff(nil, snap(now, root, ping))
	require.NoError(t, err)
	require.Equal(t, []string{"slack.thread_message_added@" + root.TS, "slack.thread_started@" + ping.TS, "slack.thread_message_added@" + ping.TS}, types(evs))
	started := evs[1]
	require.Equal(t, "slack:C1:r", started.Subject)
	require.Equal(t, "slack:C1:r:slack.thread_started:"+ping.TS, started.DedupeKey)
	require.Equal(t, core.Actor{Login: "a@x.io"}, started.Actor)
	require.Equal(t, "a@x.io", started.Data["email"])
	hist := started.Data["history"].([]any)
	require.Len(t, hist, 1)
	require.Equal(t, "context", hist[0].(map[string]any)["text"])

	// a later ping and a bot reply are plain messages
	p := snap(now, root, ping)
	again := m(3, "U2", "b@x.io", "<@UBOT> again")
	bot := threadMessage{TS: ts(now, 4), User: botID, Text: "ok", Bot: true}
	evs, err = d.Diff(&p, snap(now, root, ping, again, bot))
	require.NoError(t, err)
	require.Equal(t, []string{"slack.thread_message_added@" + again.TS, "slack.thread_message_added@" + bot.TS}, types(evs))
	require.Equal(t, core.Actor{Login: botID, Bot: true}, evs[1].Actor)

	// started on a later read, with history of all earlier messages
	first := snap(now, root)
	evs, err = d.Diff(&first, snap(now, root, ping))
	require.NoError(t, err)
	require.Equal(t, []string{"slack.thread_started@" + ping.TS, "slack.thread_message_added@" + ping.TS}, types(evs))
}

func TestDifferFirstReadWindow(t *testing.T) {
	now := t0()
	oldPing := threadMessage{TS: ts(now.Add(-11*time.Minute), 1), User: "U1", Email: "a@x.io", Text: "<@UBOT>"}
	recent := threadMessage{TS: ts(now.Add(-9*time.Minute), 1), User: "U1", Email: "a@x.io", Text: "<@UBOT> again"}
	d := NewDiffer(Config{})
	evs, err := d.Diff(nil, snap(now, oldPing))
	require.NoError(t, err)
	require.Empty(t, evs)
	// the old ping already started the thread: a recent ping is a plain message
	evs, err = d.Diff(nil, snap(now, oldPing, recent))
	require.NoError(t, err)
	require.Equal(t, []string{"slack.thread_message_added@" + recent.TS}, types(evs))
}

func TestDifferUsers(t *testing.T) {
	now := t0()
	stranger := threadMessage{TS: ts(now, 1), User: "U2", Email: "z@x.io", Text: "<@UBOT> hi"}
	noMail := threadMessage{TS: ts(now, 2), User: "U3", Text: "<@UBOT> hi"}
	ok := threadMessage{TS: ts(now, 3), User: "U1", Email: "A@x.io", Text: "<@UBOT> mine"}
	d := NewDiffer(Config{Users: []string{"a@x.io"}})
	evs, err := d.Diff(nil, snap(now, stranger, noMail, ok))
	require.NoError(t, err)
	require.Equal(t, []string{"slack.thread_started@" + ok.TS, "slack.thread_message_added@" + ok.TS}, types(evs))
	require.Empty(t, evs[0].Data["history"])

	evs, err = NewDiffer(Config{}).Diff(nil, snap(now, noMail))
	require.NoError(t, err)
	require.Len(t, evs, 2)
	require.Equal(t, "U3", evs[0].Actor.Login)
}

func TestSubjectLink(t *testing.T) {
	l, ok := NewSubjectLinks().SubjectLink("slack:C1:1700.000100")
	require.True(t, ok)
	require.Equal(t, core.Link{Label: "Slack thread", URL: "https://slack.com/app_redirect?channel=C1&message_ts=1700.000100", System: "slack", Kind: core.LinkKindThread}, l)
	for _, s := range []string{"jira:ABC-1", "slack:", "slack:C1", "slack:C1:", "slack::1.1", "slack:C1:1.1:x", ""} {
		_, ok := NewSubjectLinks().SubjectLink(s)
		require.False(t, ok, s)
	}
}

func TestRepliesUpsert(t *testing.T) {
	ctx := context.Background()
	a, c := newAPI(t)
	r := NewReplies(c)
	a.msgs = []map[string]any{{"ts": "1.0", "user": "U1", "text": "hi"}}
	got, err := r.Upsert(ctx, core.CommentSpec{Target: "C1:1.0", Marker: "m1", Body: "hello"})
	require.NoError(t, err)
	require.Equal(t, "1.1", got.ID)
	require.Contains(t, got.URL, "channel=C1&message_ts=1.1")
	require.Equal(t, "hello", a.posted["text"])
	require.Equal(t, "1.0", a.posted["thread_ts"])
	require.Equal(t, map[string]any{"event_type": MarkerEventType, "event_payload": map[string]any{"marker": "m1"}}, a.posted["metadata"])

	a.posted = nil
	a.msgs = append(a.msgs, map[string]any{"ts": "1.7", "user": botID, "text": "hello",
		"metadata": map[string]any{"event_type": MarkerEventType, "event_payload": map[string]any{"marker": "m1"}}})
	got, err = r.Upsert(ctx, core.CommentSpec{Target: "C1:1.0", Marker: "m1", Body: "changed"})
	require.NoError(t, err)
	require.Equal(t, "1.7", got.ID)
	require.Nil(t, a.posted, "an existing reply is not posted again")

	_, err = r.Upsert(ctx, core.CommentSpec{Target: "CX:1.0", Marker: "m"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = r.Upsert(ctx, core.CommentSpec{Target: "bad", Marker: "m"})
	require.Error(t, err)
}

type yamlless struct{ cfg PluginConfig }

func (d yamlless) Decode(v any) error { *(v.(*PluginConfig)) = d.cfg; return nil }

func testResolve(_ context.Context, ref string) (string, error) {
	switch ref {
	case "env:TOK":
		return "tok", nil
	case "env:SIGN":
		return signingKey, nil
	}
	return "", fmt.Errorf("unknown ref %s", ref)
}

func TestPluginContract(t *testing.T) {
	// Building resolves nothing: Secrets is nil and the build still succeeds.
	built, err := Plugin().Build(plugin.PluginDeps{Clock: sysmem.NewClock(time.Now())}, yamlless{PluginConfig{BotToken: "env:SLACK_TOK", SigningSecret: "env:SLACK_SIGN"}})
	require.NoError(t, err)
	plugin.TestPlugin(t, Plugin(), built)
	_, err = Plugin().Build(plugin.PluginDeps{}, yamlless{PluginConfig{SigningSecret: "env:SLACK_SIGN"}})
	require.ErrorContains(t, err, "plugins.slack.bot_token is required")
}

func TestSigningSecretResolvedPerWebhook(t *testing.T) {
	val, calls := "one", 0
	resolve := func(context.Context, string) (string, error) { calls++; return val, nil }
	s := NewSource(nil, Config{SigningSecret: "env:SIGN", Resolve: resolve}, sysmem.NewClock(t0()))
	body := []byte(`{"type":"url_verification","challenge":"c"}`)
	_, ok, err := s.Challenge(sign(body, t0()), body)
	require.Error(t, err) // signed with "shh", resolved "one"
	require.False(t, ok)
	val = signingKey
	_, ok, err = s.Challenge(sign(body, t0()), body)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 2, calls)
	resolve2 := func(context.Context, string) (string, error) { return "", errors.New("boom-secret-value") }
	s = NewSource(nil, Config{SigningSecret: "env:SIGN", Resolve: resolve2}, sysmem.NewClock(t0()))
	_, _, err = s.Challenge(sign(body, t0()), body)
	require.ErrorContains(t, err, "plugins.slack.signing_secret")
}
