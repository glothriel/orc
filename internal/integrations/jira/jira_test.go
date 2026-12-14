package jira_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/jira/fake"
	sysmem "orc/internal/sys/memory"
)

func t0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

type env struct {
	clock *sysmem.Clock
	fj    *fake.Jira
	c     *jira.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{clock: sysmem.NewClock(t0())}
	e.fj = fake.New(e.clock, "bot-id", "me@x", "tok")
	t.Cleanup(e.fj.Close)
	e.c = jira.NewClient(e.fj.Server().URL, "me@x", "tok", nil)
	return e
}

func (e *env) source() *jira.Source {
	return jira.NewSource(e.c, jira.Config{JQL: "project in (ABC)", WebhookToken: "hook"}, e.clock)
}

func TestCommentsContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunComments(t, func(*testing.T) (contracttest.Comments, string) {
			fj := fake.New(sysmem.NewClock(t0()), "bot", "", "")
			fj.AddIssue("ABC-1", "To Do")
			return fj, "ABC-1"
		}, "ABC-9")
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunComments(t, func(t *testing.T) (contracttest.Comments, string) {
			e := newEnv(t)
			e.fj.AddIssue("ABC-1", "To Do")
			return jira.NewComments(e.c), "ABC-1"
		}, "ABC-9")
	})
}

func TestCommentBodyAndURL(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do")
	for i := range 3 {
		e.fj.AddComment("ABC-1", "alice", "c"+string(rune('0'+i)))
	}
	c, err := jira.NewComments(e.c).Upsert(ctx, core.CommentSpec{Target: "ABC-1", Marker: "m", Body: "line one\nline two\n\nsecond"})
	require.NoError(t, err)
	require.Equal(t, e.fj.Server().URL+"/browse/ABC-1?focusedCommentId="+c.ID, c.URL)
	is, _ := e.fj.Issue("ABC-1")
	require.Len(t, is.Comments, 4)
	require.Equal(t, "line one\nline two\n\nsecond", is.Comments[3].Text)
	require.Equal(t, "bot-id", is.Comments[3].AccountID)
}

func TestChangedAndWebhook(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	for _, k := range []string{"ABC-1", "ABC-2", "ABC-3"} {
		e.fj.AddIssue(k, "To Do")
	}
	refs, cur, err := e.source().Changed(ctx, core.PollCursor{Name: "poll:jira"})
	require.NoError(t, err)
	require.Len(t, refs, 3)
	require.Equal(t, core.EntityRef{Source: "jira", Kind: "issue", ID: "ABC-1"}, refs[0])
	require.True(t, cur.At.Equal(t0().Add(-2*time.Minute)))
	e.clock.Advance(30 * time.Minute)
	_, cur, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	e.clock.Advance(5 * time.Minute)
	refs, _, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Empty(t, refs)
	e.fj.AddLabel("ABC-2", "agent")
	refs, _, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "jira", Kind: "issue", ID: "ABC-2"}}, refs)
	for i := range 120 {
		e.fj.AddIssue("BIG-"+itoa(i), "To Do")
	}
	refs, _, err = jira.NewSource(e.c, jira.Config{}, e.clock).Changed(ctx, cur)
	require.NoError(t, err)
	require.Len(t, refs, 121, "pages are followed")
	_, _, err = jira.NewSource(jira.NewClient(e.fj.Server().URL, "me@x", "bad", nil), jira.Config{}, e.clock).Changed(ctx, cur)
	require.ErrorIs(t, err, core.ErrUnauthorized)

	for _, tc := range []struct {
		name, token, body string
		want              []core.EntityRef
		err               error
	}{
		{"issue", "hook", `{"webhookEvent":"jira:issue_updated","issue":{"key":"ABC-1"}}`, []core.EntityRef{{Source: "jira", Kind: "issue", ID: "ABC-1"}}, nil},
		{"comment", "hook", `{"webhookEvent":"comment_created","comment":{},"issue":{"key":"ABC-2"}}`, []core.EntityRef{{Source: "jira", Kind: "issue", ID: "ABC-2"}}, nil},
		{"no issue", "hook", `{"webhookEvent":"project_created"}`, nil, nil},
		{"bad token", "nope", `{}`, nil, core.ErrUnauthorized},
		{"no token", "", `{}`, nil, core.ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.token != "" {
				h.Set(jira.HookTokenHeader, tc.token)
			}
			refs, err := e.source().Webhook(ctx, h, []byte(tc.body))
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, refs)
		})
	}
	h := http.Header{}
	h.Set(jira.HookTokenHeader, "hook")
	_, err = e.source().Webhook(ctx, h, []byte("{"))
	require.Error(t, err)
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func types(evs []core.Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func TestFetchAndDiff(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	d := jira.NewDiffer("bot-id")
	ref := core.EntityRef{Source: "jira", Kind: "issue", ID: "ABC-1"}
	e.fj.AddIssue("ABC-1", "To Do", "agent")
	e.fj.AddComment("ABC-1", "alice", "baseline")
	first, err := e.source().Fetch(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "", first.Data["summary"])
	require.Equal(t, "", first.Data["description"], "a null description is empty")
	e.fj.SetText("ABC-1", "Greeting", "Serve a greeting.\nIn English.")
	stored, _ := e.fj.Issue("ABC-1")
	require.Equal(t, "Greeting", stored.Summary)
	first, err = e.source().Fetch(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "Greeting", first.Data["summary"])
	require.Equal(t, "Serve a greeting.\nIn English.", first.Data["description"], "ADF as plain text")
	evs, err := d.Diff(nil, first)
	require.NoError(t, err)
	require.Equal(t, []string{"jira.label_added"}, types(evs), "first read: labels against the empty set, no comment or status events")
	require.Equal(t, "jira:ABC-1", evs[0].Subject)
	text := map[string]any{"issue": "ABC-1", "summary": "Greeting", "description": "Serve a greeting.\nIn English."}
	require.Equal(t, with(text, "label", "agent"), evs[0].Data)
	require.Equal(t, "jira:ABC-1:jira.label_added:agent@2026-01-01T12:00:00Z", evs[0].DedupeKey)

	e.clock.Advance(time.Minute)
	e.fj.RemoveLabel("ABC-1", "agent")
	e.fj.AddLabel("ABC-1", "plan-approved")
	e.fj.SetStatus("ABC-1", "In Progress")
	e.fj.AddComment("ABC-1", "alice", "answer")
	e.fj.AddComment("ABC-1", "bot-id", "from orc")
	second, err := e.source().Fetch(ctx, ref)
	require.NoError(t, err)
	evs, err = d.Diff(&first, second)
	require.NoError(t, err)
	require.Equal(t, []string{"jira.label_added", "jira.label_removed", "jira.status_changed", "jira.comment_added", "jira.comment_added"}, types(evs))
	require.Equal(t, with(text, "from", "To Do", "to", "In Progress"), evs[2].Data)
	require.Equal(t, with(text, "comment_id", evs[3].Data["comment_id"], "body", "answer"), evs[3].Data, "every event carries the issue text")
	for _, ev := range evs {
		require.Equal(t, "Greeting", ev.Data["summary"], ev.Type)
		require.Equal(t, "Serve a greeting.\nIn English.", ev.Data["description"], ev.Type)
	}
	require.Equal(t, "alice", evs[3].Actor.Login)
	require.False(t, evs[3].Actor.Bot)
	require.True(t, evs[4].Actor.Bot, "bot_account_id marks the bot")

	_, err = e.source().Fetch(ctx, core.EntityRef{Source: "jira", Kind: "issue", ID: "ABC-9"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = d.Diff(nil, core.EntitySnapshot{Data: map[string]any{"labels": "x"}})
	require.Error(t, err)
	_, err = d.Diff(&core.EntitySnapshot{Data: map[string]any{"labels": "x"}}, second)
	require.Error(t, err)
}

func TestADF(t *testing.T) {
	doc := map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "heading", "content": []any{map[string]any{"type": "text", "text": "Title"}}},
		map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "hardBreak"}, map[string]any{"type": "text", "text": "b"}}},
		map[string]any{"type": "bulletList", "content": []any{map[string]any{"type": "listItem", "content": []any{
			map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "item"}}}}}}},
	}}
	require.Equal(t, "Title\na\nb\nitem", jira.TextOf(doc))
	require.Equal(t, "plain", jira.TextOf("plain"))
	require.Equal(t, "x\ny\nz", jira.TextOf(jira.Doc("x\ny\n\n\n\nz")))
	link := func(href string) map[string]any {
		return map[string]any{"type": "text", "text": "site", "marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": href}}}}
	}
	require.Equal(t, "see site", jira.TextOf(map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": "see "}, link("https://example.com")}}), "other links keep their text")
	require.Equal(t, "see", jira.TextOf(map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": "see"}, link("https://orc.invalid/m")}}), "orc's marker link is left out")
}

func lastBlock(doc any) any {
	content := doc.(map[string]any)["content"].([]any)
	return content[len(content)-1]
}

// with returns a copy of m with the key/value pairs added.
func with(m map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// TestOrcCommentIsBot: orc posting with a person's account (no
// bot_account_id): its own comments carry the marker link in the body and
// count as a bot, the person's comments by the same account stay human.
func TestOrcCommentIsBot(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t) // the client authenticates as "bot-id", unknown to the differ
	d := jira.NewDiffer("")
	ref := core.EntityRef{Source: "jira", Kind: "issue", ID: "ABC-1"}
	e.fj.AddIssue("ABC-1", "To Do")
	first, err := e.source().Fetch(ctx, ref)
	require.NoError(t, err)
	// an old snapshot without the orc flag still decodes
	delete(first.Data, "comments")

	marker := "flow/jira:ABC-1/0a1b2c3d/ask/1"
	_, err = jira.NewComments(e.c).Upsert(ctx, core.CommentSpec{Target: "ABC-1", Marker: marker, Body: "questions"})
	require.NoError(t, err)
	is, _ := e.fj.Issue("ABC-1")
	require.Equal(t, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "orc",
		"marks": []any{map[string]any{"type": "link", "attrs": map[string]any{"href": "https://orc.invalid/flow%2Fjira:ABC-1%2F0a1b2c3d%2Fask%2F1"}}}}}},
		lastBlock(is.Comments[0].Body), "the marker: a last paragraph linking \"orc\" to orc.invalid")
	e.fj.AddComment("ABC-1", "bot-id", "answer")
	for range 3 { // more than the comments embedded in the issue: paging
		e.fj.AddComment("ABC-1", "bob", "noise")
	}
	second, err := e.source().Fetch(ctx, ref)
	require.NoError(t, err)
	evs, err := d.Diff(&first, second)
	require.NoError(t, err)
	require.Equal(t, []string{"jira.comment_added", "jira.comment_added", "jira.comment_added", "jira.comment_added", "jira.comment_added"}, types(evs))
	require.Equal(t, core.Actor{Login: "bot-id", Bot: true}, evs[0].Actor, "the marker marks orc's comment")
	require.Equal(t, "questions", evs[0].Data["body"], "the marker is not part of the text")
	require.Equal(t, core.Actor{Login: "bot-id"}, evs[1].Actor, "the same account without the marker is human")
	require.Equal(t, core.Actor{Login: "bob"}, evs[4].Actor)
}
