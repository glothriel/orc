package github_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
)

func (e *env) source() *github.Source {
	return github.NewSource(e.c, github.Config{Repos: []string{"org/api", "org/web"}, BotLogin: "my-bot"}, e.clock)
}

func TestChanged(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	n := e.gh.AddPR("org/api", "a", "main", "old")
	refs, cur, err := e.source().Changed(ctx, core.PollCursor{Name: "poll:github"})
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#1"}}, refs, "a zero cursor looks 2 minutes back")
	require.True(t, cur.At.Equal(t0().Add(-2*time.Minute)))
	require.Equal(t, "poll:github", cur.Name)

	e.clock.Advance(10 * time.Minute)
	e.gh.AddPR("org/web", "b", "main", "new")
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
	e.gh.AddLabel("org/api", n, "orc")
	e.gh.AddComment("org/api", n, fake.User{Login: "alice"}, "baseline")
	e.gh.AddReview("org/api", n, fake.User{Login: "alice"}, "COMMENTED", "baseline")

	first := fetch(t, e, "org/api#1")
	evs, err := d.Diff(nil, first)
	require.NoError(t, err)
	require.Equal(t, []string{"pr.label_added"}, types(evs), "first read: only labels, compared with the empty set")
	require.Equal(t, "orc", evs[0].Data["label"])
	require.Equal(t, "github:org/api#1", evs[0].Subject)
	require.Equal(t, "org/api#1", evs[0].Data["pr"])
	require.Equal(t, "github:org/api#1:pr.label_added:orc@2026-01-01T12:00:00Z", evs[0].DedupeKey)

	e.clock.Advance(time.Minute)
	rid := e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "CHANGES_REQUESTED", "fix it",
		fake.ReviewComment{Path: "a.go", Line: 3, Body: "here"})
	e.gh.AddReview("org/api", n, fake.User{Login: "bob"}, "PENDING", "draft")
	cid := e.gh.AddComment("org/api", n, fake.User{Login: "my-bot"}, "from orc")
	e.gh.AddComment("org/api", n, fake.User{Login: "dependabot[bot]", Bot: true}, "bump")
	e.gh.AddLabel("org/api", n, "orc") // no change
	second := fetch(t, e, "org/api#1")
	evs, err = d.Diff(&first, second)
	require.NoError(t, err)
	require.Equal(t, []string{"pr.review_submitted", "pr.comment_added", "pr.comment_added"}, types(evs))
	rv := evs[0]
	require.Equal(t, "bob", rv.Actor.Login)
	require.False(t, rv.Actor.Bot)
	require.Equal(t, "CHANGES_REQUESTED", rv.Data["state"])
	require.Equal(t, rid, rv.Data["review_id"])
	require.Equal(t, []any{map[string]any{"path": "a.go", "line": 3, "body": "here"}}, rv.Data["comments"])
	require.Equal(t, "github:org/api#1:pr.review_submitted:"+itoa(int(rid)), rv.DedupeKey)
	require.True(t, evs[1].Actor.Bot, "bot_login marks the bot")
	require.Equal(t, cid, evs[1].Data["comment_id"])
	require.True(t, evs[2].Actor.Bot, "GitHub type Bot marks the bot")

	e.clock.Advance(time.Minute)
	e.gh.MergePR("org/api", n, fake.User{Login: "carol"})
	third := fetch(t, e, "org/api#1")
	evs, err = d.Diff(&second, third)
	require.NoError(t, err)
	require.Equal(t, []string{"pr.merged"}, types(evs))
	require.Equal(t, "carol", evs[0].Actor.Login)

	m := e.gh.AddPR("org/api", "g", "main", "t")
	before := fetch(t, e, "org/api#2")
	e.gh.ClosePR("org/api", m)
	after := fetch(t, e, "org/api#2")
	evs, err = d.Diff(&before, after)
	require.NoError(t, err)
	require.Equal(t, []string{"pr.closed"}, types(evs))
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
