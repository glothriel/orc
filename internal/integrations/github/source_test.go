package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
)

func (e *env) source() *github.Source {
	return github.NewSource(e.c, github.Config{Repos: []string{"org/api", "org/web"}, BotLogin: "my-bot", Trusted: github.Trusted{Logins: []string{"alice", "bob", "carol", "dave"}}}, e.clock)
}

func TestChanged(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	n := e.gh.AddPR("org/api", "a", "main", "old")
	e.gh.SetMergeableState("org/api", n, "clean")
	refs, cur, err := e.source().Changed(ctx, core.PollCursor{Name: "poll:github"})
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#1"}}, refs, "a zero cursor looks 2 minutes back")
	require.True(t, cur.At.Equal(t0().Add(-2*time.Minute)))
	require.Equal(t, "poll:github", cur.Name)

	e.clock.Advance(10 * time.Minute)
	e.gh.SetMergeableState("org/web", e.gh.AddPR("org/web", "b", "main", "new"), "clean")
	refs, cur, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Len(t, refs, 2, "the cursor overlaps by 2 minutes")
	e.clock.Advance(10 * time.Minute)
	refs, cur, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/web#1"}}, refs)
	e.clock.Advance(10 * time.Minute)
	e.gh.AddComment("org/api", n, fake.User{Login: "alice"}, "hi")
	refs, _, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#1"}}, refs)

	for i := range 101 {
		e.gh.AddPR("org/web", "many"+itoa(i), "main", "x")
	}
	refs, _, err = e.source().Changed(ctx, cur)
	require.NoError(t, err)
	require.Len(t, refs, 102, "search pages are followed")

	broken := github.NewSource(github.NewClient(e.gh.Server().URL, "bad", nil), github.Config{Repos: []string{"org/api"}}, e.clock)
	_, _, err = broken.Changed(ctx, cur)
	require.ErrorIs(t, err, core.ErrUnauthorized)
}

// TestChangedOrgPattern: org/* searches the whole organization once and
// keeps only matching repositories; listed repositories of it are not
// searched again.
func TestChangedOrgPattern(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.gh.AddPR("org/api", "a", "main", "t")
	e.gh.AddIssue("org/new", "Issue", "body")
	e.gh.AddPR("other/x", "b", "main", "t")
	e.gh.AddPR("third/y", "c", "main", "t")
	src := github.NewSource(e.c, github.Config{Repos: []string{"Org/*", "org/api", "other/x"}}, e.clock)
	refs, _, err := src.Changed(ctx, core.PollCursor{})
	require.NoError(t, err)
	require.ElementsMatch(t, []core.EntityRef{
		{Source: "github", Kind: "pr", ID: "org/api#1"},
		{Source: "github", Kind: "issue", ID: "org/new#1"},
		{Source: "github", Kind: "pr", ID: "other/x#1"},
	}, refs, "one ref per entity, third/y is not configured")
}

func fetch(t *testing.T, e *env, id string) core.EntitySnapshot {
	t.Helper()
	snap, err := e.source().Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "pr", ID: id})
	require.NoError(t, err)
	return snap
}

func types(evs []core.Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func TestFetchAndDiff(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "f", "main", "t")
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "orc")
	e.gh.AddComment("org/api", n, fake.User{Login: "alice"}, "baseline")
	e.gh.AddReview("org/api", n, fake.User{Login: "alice"}, "COMMENTED", "baseline")

	first := fetch(t, e, "org/api#1")
	evs, err := d.Diff(nil, first)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_label_added"}, types(evs), "first read: only labels, compared with the empty set")
	require.Equal(t, "orc", evs[0].Data["label"])
	require.Equal(t, core.Actor{Login: "alice"}, evs[0].Actor, "who added the label, from its labeled event")
	require.Equal(t, "github:org/api#1", evs[0].Subject)
	require.Equal(t, "org/api#1", evs[0].Data["pr"])
	require.Equal(t, "github:org/api#1:github.pr_label_added:orc@2026-01-01T12:00:00Z", evs[0].DedupeKey)

	e.clock.Advance(time.Minute)
	rid := e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "CHANGES_REQUESTED", "fix it",
		fake.ReviewComment{Path: "a.go", Line: 3, Body: "here"})
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "PENDING", "draft")
	cid := e.gh.AddComment("org/api", n, fake.User{Login: "my-bot"}, "from orc")
	e.gh.AddComment("org/api", n, fake.User{Login: "dependabot[bot]", Bot: true}, "bump")
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "orc") // no change
	second := fetch(t, e, "org/api#1")
	evs, err = d.Diff(&first, second)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_review_submitted", "github.pr_comment_added", "github.pr_comment_added"}, types(evs))
	rv := evs[0]
	require.Equal(t, "bob", rv.Actor.Login)
	require.False(t, rv.Actor.Bot)
	require.Equal(t, "CHANGES_REQUESTED", rv.Data["state"])
	require.Equal(t, rid, rv.Data["review_id"])
	require.Equal(t, []any{map[string]any{"comment_id": rv.Data["comments"].([]any)[0].(map[string]any)["comment_id"], "in_reply_to_id": int64(0), "path": "a.go", "line": 3, "body": "here"}}, rv.Data["comments"])
	require.NotZero(t, rv.Data["comments"].([]any)[0].(map[string]any)["comment_id"])
	require.Equal(t, "github:org/api#1:github.pr_review_submitted:"+itoa(int(rid)), rv.DedupeKey)
	require.True(t, evs[1].Actor.Bot, "bot_login marks the bot")
	require.Equal(t, cid, evs[1].Data["comment_id"])
	require.True(t, evs[2].Actor.Bot, "GitHub type Bot marks the bot")

	e.clock.Advance(time.Minute)
	e.gh.MergePR("org/api", n, fake.User{Login: "carol"})
	third := fetch(t, e, "org/api#1")
	evs, err = d.Diff(&second, third)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_merged"}, types(evs))
	require.Equal(t, "carol", evs[0].Actor.Login)

	m := e.gh.AddPR("org/api", "g", "main", "t")
	before := fetch(t, e, "org/api#2")
	e.gh.ClosePR("org/api", m)
	after := fetch(t, e, "org/api#2")
	evs, err = d.Diff(&before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_closed"}, types(evs))
	evs, err = d.Diff(nil, after)
	require.NoError(t, err)
	require.Empty(t, evs, "first read of a closed PR: baseline")

	_, err = e.source().Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#9"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = e.source().Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "pr", ID: "bad"})
	require.Error(t, err)
	_, err = d.Diff(nil, core.EntitySnapshot{Data: map[string]any{"number": "x"}})
	require.Error(t, err)
	_, err = d.Diff(&core.EntitySnapshot{Data: map[string]any{"number": "x"}}, after)
	require.Error(t, err)
}

// TestFetchCI: the snapshot carries the GitHub workflow run result of the head
// commit; runs of other commits are ignored, every page of runs is read,
// and a run does not update the pull request.
func TestFetchCI(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "ci", "main", "t")
	pr, _ := e.gh.PR("org/api", n)
	require.Len(t, pr.HeadSHA, 40)
	ciOf := func(s core.EntitySnapshot) map[string]any {
		c, ok := s.Data["ci"].(map[string]any)
		require.True(t, ok)
		return c
	}

	first := fetch(t, e, "org/api#1")
	require.Equal(t, map[string]any{"sha": pr.HeadSHA, "state": "none", "failed": []any{}}, ciOf(first))

	e.clock.Advance(10 * time.Minute)
	e.gh.AddRun("org/api", fake.Run{HeadSHA: "other", WorkflowID: 1, Name: "test", Status: "completed", Conclusion: "failure"})
	test := e.gh.AddRun("org/api", fake.Run{HeadSHA: pr.HeadSHA, WorkflowID: 1, Name: "test", Status: "in_progress"})
	for i := range 100 { // newer runs come first: the test run is on the second page
		e.gh.AddRun("org/api", fake.Run{HeadSHA: pr.HeadSHA, WorkflowID: int64(100 + i), Name: "lint" + itoa(i), Status: "completed", Conclusion: "success"})
	}
	second := fetch(t, e, "org/api#1")
	require.Equal(t, "pending", ciOf(second)["state"])

	e.gh.UpdateRun("org/api", test, "completed", "failure")
	third := fetch(t, e, "org/api#1")
	require.Equal(t, map[string]any{"sha": pr.HeadSHA, "state": "failure", "failed": []any{map[string]any{
		"workflow": "test", "conclusion": "failure", "url": "https://github.test/org/api/actions/runs/" + itoa(int(test)),
	}}}, ciOf(third))
	evs, err := d.Diff(&second, third)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_ci_failed"}, types(evs))

	after, _ := e.gh.PR("org/api", n)
	require.True(t, after.Updated.Equal(pr.Updated), "runs do not update the pull request")
}

// count returns how many requests the fake served as req ("METHOD /path").
func count(e *env, req string) int {
	n := 0
	for _, r := range e.gh.Requests() {
		if r == req {
			n++
		}
	}
	return n
}

// TestChangedCI: Changed adds the open pull requests whose workflow runs
// changed since the cursor, although runs do not update them; runs are
// listed only in repositories with an open pull request, created at most
// 6 hours before the cursor, and mapped to pull requests through the
// run's list or, when empty, its commit.
func TestChangedCI(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := github.NewSource(e.c, github.Config{Repos: []string{"org/api", "org/web", "org/idle"}}, e.clock)
	api := e.gh.AddPR("org/api", "a", "main", "t")
	closed := e.gh.AddPR("org/api", "b", "main", "t")
	e.gh.ClosePR("org/api", closed)
	web := e.gh.AddPR("org/web", "c", "main", "t")
	e.gh.SetMergeableState("org/api", api, "clean")
	e.gh.SetMergeableState("org/web", web, "clean")
	e.gh.ClosePR("org/idle", e.gh.AddPR("org/idle", "d", "main", "t"))
	sha := func(repo string, n int) string { p, _ := e.gh.PR(repo, n); return p.HeadSHA }
	old := e.gh.AddRun("org/api", fake.Run{HeadSHA: sha("org/api", api), WorkflowID: 1, Name: "test", Status: "in_progress"})

	e.clock.Advance(7*time.Hour - time.Minute)
	e.gh.AddRun("org/web", fake.Run{HeadSHA: sha("org/web", web), WorkflowID: 1, Name: "test", Status: "completed", Conclusion: "failure"})
	e.clock.Advance(time.Minute)
	cursor := core.PollCursor{At: e.clock.Now()}
	e.gh.UpdateRun("org/api", old, "completed", "failure")
	refs, _, err := src.Changed(ctx, cursor)
	require.NoError(t, err)
	require.Empty(t, refs, "a run created over 6 hours before the cursor is not listed, one updated before it is ignored")
	require.Equal(t, 1, count(e, "GET /repos/org/api/actions/runs"))
	require.Equal(t, 1, count(e, "GET /repos/org/web/actions/runs"))
	require.Zero(t, count(e, "GET /repos/org/idle/actions/runs"), "a repository without open pull requests")

	e.clock.Advance(time.Minute)
	e.gh.AddRun("org/api", fake.Run{HeadSHA: sha("org/api", api), WorkflowID: 2, Name: "lint", Status: "in_progress"})
	e.gh.AddRun("org/api", fake.Run{HeadSHA: sha("org/api", closed), WorkflowID: 1, Name: "test", Status: "completed",
		Conclusion: "failure", NoPullRequests: true})
	for range 2 { // a fork: mapped through the commit, asked once
		e.gh.AddRun("org/web", fake.Run{HeadSHA: sha("org/web", web), WorkflowID: 2, Name: "lint", Status: "queued", NoPullRequests: true})
	}
	e.gh.AddRun("org/web", fake.Run{HeadSHA: sha("org/api", api), WorkflowID: 3, Name: "x", Status: "queued", NoPullRequests: true})
	e.gh.AddComment("org/api", api, fake.User{Login: "alice"}, "also updated")
	refs, _, err = src.Changed(ctx, cursor)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{
		{Source: "github", Kind: "pr", ID: "org/api#1"},
		{Source: "github", Kind: "pr", ID: "org/web#1"},
	}, refs, "once each; the closed pull request and the commit of another repository's are ignored")
	require.Equal(t, 1, count(e, "GET /repos/org/web/commits/"+sha("org/web", web)+"/pulls"))
	require.Equal(t, 1, count(e, "GET /repos/org/api/commits/"+sha("org/api", closed)+"/pulls"))
	require.Zero(t, count(e, "GET /repos/org/idle/actions/runs"))
}

// TestChangedCIOrgPattern: one search finds the open pull requests of
// every scope; runs are listed only in configured repositories.
func TestChangedCIOrgPattern(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := github.NewSource(e.c, github.Config{Repos: []string{"Org/*", "other/x"}}, e.clock)
	api := e.gh.AddPR("org/api", "a", "main", "t")
	x := e.gh.AddPR("other/x", "b", "main", "t")
	third := e.gh.AddPR("third/y", "c", "main", "t")
	e.gh.SetMergeableState("org/api", api, "clean")
	e.gh.SetMergeableState("other/x", x, "clean")
	e.clock.Advance(time.Hour)
	cursor := core.PollCursor{At: e.clock.Now()}
	for _, pr := range []struct {
		repo string
		n    int
	}{{"org/api", api}, {"other/x", x}, {"third/y", third}} {
		p, _ := e.gh.PR(pr.repo, pr.n)
		e.gh.AddRun(pr.repo, fake.Run{HeadSHA: p.HeadSHA, WorkflowID: 1, Name: "test", Status: "in_progress"})
	}
	refs, _, err := src.Changed(ctx, cursor)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{
		{Source: "github", Kind: "pr", ID: "org/api#1"},
		{Source: "github", Kind: "pr", ID: "other/x#1"},
	}, refs)
	require.Equal(t, 5, count(e, "GET /search/issues"), "2 per scope and 1 for open pull requests")
	require.Zero(t, count(e, "GET /repos/third/y/actions/runs"))
}

// TestCIFailedByPolling: a failing run is noticed by polling alone and
// diffs to github.pr_ci_failed; a rerun failing again does so once more.
func TestCIFailedByPolling(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src, d := e.source(), github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "ci", "main", "t")
	pr, _ := e.gh.PR("org/api", n)
	ref := core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#1"}
	var last *core.EntitySnapshot
	cur := core.PollCursor{Name: "poll:github"}
	// poll runs a pass as the poller and reconciler do and returns the
	// events of the polled pull request.
	poll := func() []string {
		t.Helper()
		refs, next, err := src.Changed(ctx, cur)
		require.NoError(t, err)
		require.Equal(t, []core.EntityRef{ref}, refs)
		cur = next
		snap, err := src.Fetch(ctx, ref)
		require.NoError(t, err)
		evs, err := d.Diff(last, snap)
		require.NoError(t, err)
		last = &snap
		return types(evs)
	}
	require.Empty(t, poll(), "baseline")

	e.clock.Advance(time.Minute)
	run := e.gh.AddRun("org/api", fake.Run{HeadSHA: pr.HeadSHA, WorkflowID: 1, Name: "test", Status: "in_progress"})
	e.clock.Advance(5 * time.Minute)
	e.gh.UpdateRun("org/api", run, "completed", "failure")
	e.clock.Advance(time.Minute)
	require.Equal(t, []string{"github.pr_ci_failed"}, poll())

	e.clock.Advance(5 * time.Minute)
	e.gh.UpdateRun("org/api", run, "in_progress", "")
	e.clock.Advance(time.Minute)
	require.Empty(t, poll(), "the rerun is pending")
	e.clock.Advance(5 * time.Minute)
	e.gh.UpdateRun("org/api", run, "completed", "failure")
	e.clock.Advance(time.Minute)
	require.Equal(t, []string{"github.pr_ci_failed"}, poll())
}

// TestWebhookWorkflowRun: a workflow_run delivery yields the pull
// requests the run lists or, when it lists none, those of its commit.
func TestWebhookWorkflowRun(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := github.NewSource(e.c, github.Config{WebhookSecret: "s3", Repos: []string{"org/api"}}, e.clock)
	n := e.gh.AddPR("org/api", "a", "main", "t")
	pr, _ := e.gh.PR("org/api", n)
	want := []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#1"}}
	listed := `{"action":"completed","repository":{"full_name":"org/api"},"workflow_run":{"id":5,"head_sha":"x","pull_requests":[{"number":1}]}}`
	fork := `{"action":"requested","repository":{"full_name":"org/api"},"workflow_run":{"id":6,"head_sha":"` + pr.HeadSHA + `","pull_requests":[]}}`
	other := `{"action":"completed","repository":{"full_name":"org/web"},"workflow_run":{"id":7,"head_sha":"x","pull_requests":[{"number":1}]}}`
	hook := func(body, sig string) ([]core.EntityRef, error) {
		h := http.Header{}
		h.Set("X-GitHub-Event", "workflow_run")
		h.Set("X-Hub-Signature-256", sig)
		return src.Webhook(ctx, h, []byte(body))
	}

	refs, err := hook(listed, sign("s3", listed))
	require.NoError(t, err)
	require.Equal(t, want, refs)
	require.Zero(t, count(e, "GET /repos/org/api/commits/x/pulls"), "the run's list is used as is")

	refs, err = hook(fork, sign("s3", fork))
	require.NoError(t, err)
	require.Equal(t, want, refs)
	require.Equal(t, 1, count(e, "GET /repos/org/api/commits/"+pr.HeadSHA+"/pulls"))

	refs, err = hook(other, sign("s3", other))
	require.NoError(t, err)
	require.Nil(t, refs, "other repository")

	_, err = hook(listed, sign("nope", listed))
	require.ErrorIs(t, err, core.ErrUnauthorized)
}

// TestFakeWorkflowRunWebhook: the fake delivers a workflow_run webhook
// when a run is added or updated, without touching the pull request.
func TestFakeWorkflowRunWebhook(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := github.NewSource(e.c, github.Config{WebhookSecret: "s3", Repos: []string{"org/api"}}, e.clock)
	type delivery struct {
		h    http.Header
		body []byte
	}
	got := make(chan delivery, 10)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- delivery{r.Header.Clone(), body}
	}))
	t.Cleanup(recv.Close)
	n := e.gh.AddPR("org/api", "a", "main", "t")
	pr, _ := e.gh.PR("org/api", n)
	e.gh.SetWebhook(recv.URL, "s3")
	e.clock.Advance(time.Minute)

	run := e.gh.AddRun("org/api", fake.Run{HeadSHA: pr.HeadSHA, WorkflowID: 1, Name: "test", Status: "queued"})
	e.gh.UpdateRun("org/api", run, "completed", "failure")
	e.gh.AddRun("org/api", fake.Run{HeadSHA: pr.HeadSHA, WorkflowID: 2, Name: "lint", Status: "queued", NoPullRequests: true})
	for range 3 {
		select {
		case d := <-got:
			require.Equal(t, "workflow_run", d.h.Get("X-GitHub-Event"))
			refs, err := src.Webhook(ctx, d.h, d.body)
			require.NoError(t, err)
			require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#1"}}, refs)
		case <-time.After(5 * time.Second):
			t.Fatal("no webhook delivered")
		}
	}
	select {
	case d := <-got:
		t.Fatalf("unexpected delivery %s %s", d.h.Get("X-GitHub-Event"), d.body)
	case <-time.After(100 * time.Millisecond):
	}
	after, _ := e.gh.PR("org/api", n)
	require.True(t, after.Updated.Equal(pr.Updated), "runs do not update the pull request")
}

// TestConflictedEvent: github.pr_conflicted on the first read of a dirty PR and on
// a transition to dirty; never for unknown or dirty to dirty.
func TestConflictedEvent(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "f", "main", "t")
	diff := func(prev *core.EntitySnapshot) (core.EntitySnapshot, []core.Event) {
		cur := fetch(t, e, "org/api#1")
		evs, err := d.Diff(prev, cur)
		require.NoError(t, err)
		return cur, evs
	}
	a, evs := diff(nil)
	require.Equal(t, "unknown", a.Data["mergeable_state"], "null is stored as unknown")
	require.NotEmpty(t, a.Data["head_sha"])
	require.Empty(t, evs)

	e.gh.SetMergeableState("org/api", n, "clean")
	b, evs := diff(&a)
	require.Empty(t, evs)
	e.gh.SetMergeableState("org/api", n, "dirty")
	c, evs := diff(&b)
	require.Equal(t, []string{"github.pr_conflicted"}, types(evs))
	require.Equal(t, core.Actor{Login: "", Bot: true}, evs[0].Actor)
	require.Equal(t, c.Data["head_sha"], evs[0].Data["sha"])
	key := evs[0].DedupeKey
	_, evs = diff(&c)
	require.Empty(t, evs, "dirty to dirty")

	e.gh.SetMergeableState("org/api", n, "unknown")
	u, evs := diff(&c)
	require.Empty(t, evs)
	e.gh.SetMergeableState("org/api", n, "dirty")
	_, evs = diff(&u)
	require.Equal(t, key, evs[0].DedupeKey, "same SHA, same key")

	// first read of a dirty PR
	m := e.gh.AddPR("org/api", "g", "main", "t")
	e.gh.SetMergeableState("org/api", m, "dirty")
	cur := fetch(t, e, "org/api#2")
	evs, err := d.Diff(nil, cur)
	require.NoError(t, err)
	require.Equal(t, []string{"github.pr_conflicted"}, types(evs))
}

// TestChangedConflict: a base push makes a stale open PR dirty without
// touching it; Changed returns it until resolved and the differ emits
// github.pr_conflicted once. Unknown PRs are returned until computed, clean ones
// cost one GET and no snapshot read; a failing GET fails the pass.
func TestChangedConflict(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src, d := e.source(), github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "a", "main", "t")
	other := e.gh.AddPR("org/api", "b", "main", "t")
	closed := e.gh.AddPR("org/api", "c", "main", "t")
	e.gh.ClosePR("org/api", closed)
	e.gh.SetMergeableState("org/api", n, "clean")
	e.gh.SetMergeableState("org/api", other, "clean")
	ref := core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#1"}

	e.clock.Advance(time.Hour)
	cur := core.PollCursor{At: e.clock.Now()}
	refs, _, err := src.Changed(ctx, cur)
	require.NoError(t, err)
	require.Empty(t, refs, "clean PRs cause no snapshot reads")
	require.Equal(t, 2, count(e, "GET /repos/org/api/pulls/1")+count(e, "GET /repos/org/api/pulls/2"), "one GET per open PR")
	require.Zero(t, count(e, "GET /repos/org/api/pulls/3"))

	last := fetch(t, e, "org/api#1")
	e.gh.SetMergeableState("org/api", n, "dirty") // a base push
	var all []string
	for range 2 {
		refs, _, err = src.Changed(ctx, cur)
		require.NoError(t, err)
		require.Equal(t, []core.EntityRef{ref}, refs)
		snap := fetch(t, e, "org/api#1")
		evs, err := d.Diff(&last, snap)
		require.NoError(t, err)
		all = append(all, types(evs)...)
		last = snap
	}
	require.Equal(t, []string{"github.pr_conflicted"}, all, "emitted once")

	e.gh.SetMergeableState("org/api", n, "unknown")
	refs, _, err = src.Changed(ctx, cur)
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{ref}, refs, "unknown is re-read")
	e.gh.SetMergeableState("org/api", n, "clean")
	refs, _, err = src.Changed(ctx, cur)
	require.NoError(t, err)
	require.Empty(t, refs)

	broken := github.NewSource(github.NewClient(e.gh.Server().URL, "bad", nil), github.Config{Repos: []string{"org/api"}}, e.clock)
	_, _, err = broken.Changed(ctx, cur)
	require.Error(t, err)
}

func TestSubscribed(t *testing.T) {
	src := github.NewSource(nil, github.Config{Repos: []string{"org/api"}}, nil)
	pr := func(typ string, match map[string]any) core.Subscription {
		return core.Subscription{ID: "w/n/1", Events: []core.EventFilter{{Type: typ, Match: match}}}
	}
	got := src.Subscribed([]core.Subscription{
		pr("github.pr_comment_added", map[string]any{"pr": "org/api#3"}),
		pr("github.pr_ci_failed", map[string]any{"pr": "org/api#3"}),
		pr("github.pr_merged", map[string]any{"pr": "org/web#4"}),
		pr("github.pr_merged", map[string]any{"pr": 5}),
		pr("github.pr_merged", map[string]any{"pr": "org/api#x"}),
		pr("github.pr_merged", nil),
		pr("github.issue_comment_added", map[string]any{"pr": "org/api#6"}),
		pr("jira.issue_updated", map[string]any{"pr": "org/api#7"}),
	})
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#3"}}, got)
}

func TestReviewReplies(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "f", "main", "t")
	e.gh.AddReview("org/api", n, fake.User{Login: "alice"}, "COMMENTED", "baseline")
	first := fetch(t, e, "org/api#1")

	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 500, Path: "a.go", Line: 1, Body: "root"})
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 501, InReplyTo: 500, Path: "a.go", Line: 1, Body: "human reply"})
	marked := github.MarkerTag("x") + "\nfixed"
	e.gh.AddReview("org/api", n, fake.User{Login: "alice"}, "COMMENTED", "", fake.ReviewComment{ID: 502, InReplyTo: 500, Path: "a.go", Line: 1, Body: marked})
	e.gh.AddReview("org/api", n, fake.User{Login: "alice"}, "COMMENTED", "human body", fake.ReviewComment{ID: 503, InReplyTo: 500, Path: "a.go", Line: 1, Body: marked})
	second := fetch(t, e, "org/api#1")
	evs, err := d.Diff(&first, second)
	require.NoError(t, err)
	require.Len(t, evs, 4)
	cm := func(i int) map[string]any { return evs[i].Data["comments"].([]any)[0].(map[string]any) }
	require.EqualValues(t, 500, cm(0)["comment_id"])
	require.EqualValues(t, 0, cm(0)["in_reply_to_id"])
	require.EqualValues(t, 501, cm(1)["comment_id"])
	require.EqualValues(t, 500, cm(1)["in_reply_to_id"])
	require.False(t, evs[1].Actor.Bot)
	require.Equal(t, "bob", evs[1].Actor.Login)
	require.True(t, evs[2].Actor.Bot, "marked reply by a human account is a bot")
	require.False(t, evs[3].Actor.Bot, "unmarked body: a normal event")
}

func TestFakeReplyRoute(t *testing.T) {
	e := newEnv(t)
	n := e.gh.AddPR("org/api", "f", "main", "t")
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 700, Path: "a.go", Line: 2, Body: "root"})
	call := func(method, path, body string) (int, map[string]any, []map[string]any) {
		req, err := http.NewRequest(method, e.gh.Server().URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var one map[string]any
		var many []map[string]any
		_ = json.Unmarshal(raw, &one)
		_ = json.Unmarshal(raw, &many)
		return resp.StatusCode, one, many
	}
	code, out, _ := call(http.MethodPost, "/repos/org/api/pulls/1/comments/700/replies", `{"body":"ok"}`)
	require.Equal(t, http.StatusCreated, code)
	require.EqualValues(t, 700, out["in_reply_to_id"])
	_, _, list := call(http.MethodGet, "/repos/org/api/pulls/1/comments", "")
	require.Len(t, list, 2)
	require.EqualValues(t, 0, list[0]["in_reply_to_id"])
	require.EqualValues(t, 700, list[1]["in_reply_to_id"])
	code, _, _ = call(http.MethodPost, "/repos/org/api/pulls/1/comments/999/replies", `{"body":"x"}`)
	require.Equal(t, http.StatusNotFound, code)
}

func TestReviewReplyBoundary(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	rr := github.NewReviewReplies(e.c)
	n := e.gh.AddPR("org/api", "f", "main", "t")
	other := e.gh.AddPR("org/api", "g", "main", "u")
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 800, Path: "a.go", Line: 1, Body: "root"})
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 801, InReplyTo: 800, Path: "a.go", Line: 1, Body: "more"})
	e.gh.AddReview("org/api", other, fake.User{Login: "bob"}, "COMMENTED", "", fake.ReviewComment{ID: 810, Path: "b.go", Line: 1, Body: "elsewhere"})
	target := fmt.Sprintf("org/api#%d", n)
	roots := func() (replies int) {
		for _, c := range e.gh.ReviewComments("org/api", n) {
			if c.InReplyTo == 800 {
				replies++
			}
		}
		return
	}

	// a reply id is redirected to the thread root
	c, err := rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 801, Marker: "m1", Body: "done"})
	require.NoError(t, err)
	require.NotEmpty(t, c.ID)
	require.Contains(t, c.URL, "discussion_r")
	got := e.gh.ReviewComments("org/api", n)
	last := got[len(got)-1]
	require.EqualValues(t, 800, last.InReplyTo, "posted to the thread root")
	require.Equal(t, "done\n\n"+github.MarkerTag("m1"), last.Body)

	// a retry posts nothing and returns the same reply
	before := roots()
	again, err := rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 800, Marker: "m1", Body: "done"})
	require.NoError(t, err)
	require.Equal(t, c, again)
	require.Equal(t, before, roots())
	// another marker is another reply
	_, err = rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 800, Marker: "m2", Body: "again"})
	require.NoError(t, err)
	require.Equal(t, before+1, roots())

	// unknown comment, comment of another pull request
	_, err = rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 12345, Marker: "m3", Body: "x"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 810, Marker: "m3", Body: "x"})
	require.ErrorIs(t, err, core.ErrNotFound)
	require.ErrorContains(t, err, "810")

	// locked and closed pull requests
	e.gh.LockPR("org/api", n)
	_, err = rr.Reply(ctx, core.ReviewReplySpec{Target: target, CommentID: 800, Marker: "m4", Body: "x"})
	require.ErrorContains(t, err, "locked")
	e.gh.ClosePR("org/api", other)
	_, err = rr.Reply(ctx, core.ReviewReplySpec{Target: fmt.Sprintf("org/api#%d", other), CommentID: 810, Marker: "m4", Body: "x"})
	require.ErrorContains(t, err, "closed")
}

func TestPRLabelRemoved(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddPR("org/api", "f", "main", "t")
	alice := fake.User{Login: "alice"}
	e.gh.AddLabel("org/api", n, alice, "spike")
	e.gh.AddLabel("org/api", n, alice, "keep")
	e.gh.AddLabel("org/api", n, alice, "again")
	diff := func(prev *core.EntitySnapshot, cur core.EntitySnapshot) []core.Event {
		t.Helper()
		evs, err := d.Diff(prev, cur)
		require.NoError(t, err)
		return evs
	}
	first := fetch(t, e, "org/api#1")
	require.NotContains(t, types(diff(nil, first)), "github.pr_label_removed", "the first read gives no removal")

	e.clock.Advance(time.Minute)
	e.gh.RemoveLabel("org/api", n, "spike", fake.User{Login: "bob"})
	e.gh.RemoveLabel("org/api", n, "again", fake.User{Login: "bob"})
	e.gh.AddLabel("org/api", n, fake.User{Login: "carol"}, "again")
	second := fetch(t, e, "org/api#1")
	evs := diff(&first, second)
	require.Equal(t, []string{"github.pr_label_removed"}, types(evs), "a re-added label is not a removal")
	require.Equal(t, "spike", evs[0].Data["label"])
	require.Equal(t, core.Actor{Login: "bob"}, evs[0].Actor)
	require.Equal(t, "github:org/api#1:github.pr_label_removed:spike@2026-01-01T12:01:00Z", evs[0].DedupeKey)
	require.Equal(t, evs[0].DedupeKey, diff(&first, fetch(t, e, "org/api#1"))[0].DedupeKey, "a second fetch dedupes")

	e.clock.Advance(time.Minute)
	e.gh.RemoveLabel("org/api", n, "keep", fake.User{Login: "my-bot", Bot: true})
	evs = diff(&second, fetch(t, e, "org/api#1"))
	require.Equal(t, []string{"github.pr_label_removed"}, types(evs))
	require.True(t, evs[0].Actor.Bot)
}
