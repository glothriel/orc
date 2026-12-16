package github_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

func TestIssueCommentsContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunComments(t, func(*testing.T) (contracttest.Comments, string) {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			return gh, "org/api#" + itoa(gh.AddIssue("org/api", "t", "b"))
		}, "org/api#99")
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunComments(t, func(t *testing.T) (contracttest.Comments, string) {
			e := newEnv(t)
			return github.NewComments(e.c), "org/api#" + itoa(e.gh.AddIssue("org/api", "t", "b"))
		}, "org/api#99")
	})
}

func TestChangedIssues(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	pr := e.gh.AddPR("org/api", "a", "main", "pr")
	is := e.gh.AddIssue("org/api", "Greeting", "Say hello.")
	require.Equal(t, 2, is, "issues and pull requests share numbers")
	refs, _, err := e.source().Changed(ctx, core.PollCursor{Name: "poll:github"})
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#" + itoa(pr)},
		{Source: "github", Kind: "issue", ID: "org/api#2"}}, refs)
}

func TestFetchAndDiffIssue(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddIssue("org/api", "Greeting", "Say hello.")
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "agent")
	e.gh.AddComment("org/api", n, fake.User{Login: "alice"}, "baseline")
	ref := core.EntityRef{Source: "github", Kind: "issue", ID: "org/api#1"}
	first, err := e.source().Fetch(context.Background(), ref)
	require.NoError(t, err)
	evs, err := d.Diff(nil, first)
	require.NoError(t, err)
	require.Equal(t, []string{"github.issue_label_added"}, types(evs), "first read: only labels")
	ev := evs[0]
	require.Equal(t, "github:org/api#1", ev.Subject)
	require.Equal(t, map[string]any{"repo": "org/api", "number": 1, "issue": "org/api#1", "title": "Greeting",
		"description": "Say hello.", "label": "agent"}, ev.Data)
	require.Equal(t, "github:org/api#1:github.issue_label_added:agent@2026-01-01T12:00:00Z", ev.DedupeKey)
	require.Equal(t, core.Actor{Login: "alice"}, ev.Actor)

	e.clock.Advance(time.Minute)
	e.gh.SetIssueText("org/api", n, "Greeting v2", "Say hello twice.")
	cid := e.gh.AddComment("org/api", n, fake.User{Login: "bob"}, "1 ok")
	e.gh.AddComment("org/api", n, fake.User{Login: "My-Bot"}, "from orc")
	e.gh.AddComment("org/api", n, fake.User{Login: "app[bot]", Bot: true}, "from an app")
	e.gh.AddLabel("org/api", n, fake.User{Login: "bob"}, "resume")
	second, err := e.source().Fetch(context.Background(), ref)
	require.NoError(t, err)
	evs, err = d.Diff(&first, second)
	require.NoError(t, err)
	require.Equal(t, []string{"github.issue_label_added", "github.issue_comment_added", "github.issue_comment_added", "github.issue_comment_added"}, types(evs))
	require.Equal(t, "resume", evs[0].Data["label"])
	require.Equal(t, core.Actor{Login: "bob"}, evs[0].Actor)
	c := evs[1]
	require.Equal(t, "bob", c.Actor.Login)
	require.False(t, c.Actor.Bot)
	require.Equal(t, "1 ok", c.Data["body"])
	require.Equal(t, cid, c.Data["comment_id"])
	require.Equal(t, "Say hello twice.", c.Data["description"])
	require.Equal(t, "Greeting v2", c.Data["title"])
	require.True(t, evs[2].Actor.Bot, "bot_login (any case) marks the bot")
	require.True(t, evs[3].Actor.Bot, "type Bot marks the bot")

	_, err = d.Diff(nil, core.EntitySnapshot{Ref: ref, Data: map[string]any{"number": "x"}})
	require.Error(t, err)
	_, err = d.Diff(&core.EntitySnapshot{Ref: ref, Data: map[string]any{"number": "x"}}, second)
	require.Error(t, err)
	_, err = e.source().Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "issue", ID: "org/api#9"})
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestLabelActor(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddIssue("org/api", "t", "b")
	ref := core.EntityRef{Source: "github", Kind: "issue", ID: "org/api#1"}
	fetchDiff := func(prev *core.EntitySnapshot) (core.EntitySnapshot, []core.Event) {
		t.Helper()
		cur, err := e.source().Fetch(context.Background(), ref)
		require.NoError(t, err)
		evs, err := d.Diff(prev, cur)
		require.NoError(t, err)
		return cur, evs
	}

	// re-added by someone else: the last labeled event wins; orc's own label is a bot's
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "agent")
	e.gh.RemoveLabel("org/api", n, "agent", fake.User{Login: "bob"})
	e.gh.AddLabel("org/api", n, fake.User{Login: "carol"}, "agent")
	_, err := github.NewPullRequests(e.c).Ensure(context.Background(), core.PullRequestSpec{Repo: "org/api", Head: "h", Base: "main", Title: "x", Labels: []string{"stage:plan"}})
	require.NoError(t, err)
	_, evs := fetchDiff(nil)
	require.Len(t, evs, 1)
	require.Equal(t, core.Actor{Login: "carol"}, evs[0].Actor)
	pr, err := e.source().Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#2"})
	require.NoError(t, err)
	evs, err = d.Diff(nil, pr)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "my-bot", evs[0].Actor.Login)
	require.True(t, evs[0].Actor.Bot)

	// listed late: looked up again a second later
	e.clock.Advance(time.Minute)
	prev, _ := fetchDiff(nil)
	e.gh.DelayLabelEvents(2 * time.Second)
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "resume")
	type result struct {
		snap core.EntitySnapshot
		evs  []core.Event
	}
	async := func(prev *core.EntitySnapshot) <-chan result {
		ch := make(chan result, 1)
		go func() { s, evs := fetchDiff(prev); ch <- result{s, evs} }()
		return ch
	}
	got := async(&prev)
	for range 2 {
		e.clock.BlockUntil(1)
		e.clock.Advance(time.Second)
	}
	r := <-got
	require.Len(t, r.evs, 1)
	require.Equal(t, core.Actor{Login: "alice"}, r.evs[0].Actor)

	// never listed (renamed since, or very late): no actor after the retries
	e.gh.DelayLabelEvents(time.Hour)
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "late")
	got = async(&r.snap)
	for range 3 {
		e.clock.BlockUntil(1)
		e.clock.Advance(time.Second)
	}
	r = <-got
	require.Len(t, r.evs, 1)
	require.Equal(t, "late", r.evs[0].Data["label"])
	require.Equal(t, core.Actor{}, r.evs[0].Actor)

	// an entity not updated recently is not retried
	e.clock.Advance(time.Minute)
	e.gh.SetIssueText("org/api", n, "t", "b")
	e.clock.Advance(time.Minute)
	_, evs = fetchDiff(&r.snap)
	require.Empty(t, evs, "labels without an event are not added again")
}

func TestFakeIssueAPI(t *testing.T) {
	e := newEnv(t)
	n := e.gh.AddIssue("org/api", "t", "b")
	is, ok := e.gh.Issue("org/api", n)
	require.True(t, ok)
	require.Equal(t, "open", is.State)
	_, ok = e.gh.Issue("org/api", 42)
	require.False(t, ok)
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "agent")
	e.gh.RemoveLabel("org/api", n, "agent", fake.User{Login: "bob"})
	is, _ = e.gh.Issue("org/api", n)
	require.Empty(t, is.Labels)
	// labels through the API work on issues too
	pr, err := github.NewPullRequests(e.c).Ensure(context.Background(), core.PullRequestSpec{Repo: "org/api", Head: "h", Base: "main", Title: "x", Labels: []string{"stage:plan"}})
	require.NoError(t, err)
	require.Equal(t, 2, pr.Number)
	p, _ := e.gh.PR("org/api", 2)
	require.Equal(t, []string{"stage:plan"}, p.Labels)
	e.gh.AddComment("org/api", n, fake.User{Login: "alice"}, "hi")
	require.Equal(t, []string{"hi"}, e.gh.CommentsBy("org/api", n, "alice"))
	require.Empty(t, e.gh.CommentsBy("org/api", n, "bob"))
}

func TestFakeMerger(t *testing.T) {
	e := newEnv(t)
	prs := github.NewPullRequests(e.c)
	n := e.gh.AddPR("org/api", "h", "main", "t")
	var seen []string
	fail := true
	e.gh.SetMerger(func(pr fake.PR, method string) error {
		seen = append(seen, pr.Head+">"+pr.Base+":"+method)
		if fail {
			return errors.New("conflict")
		}
		return nil
	})
	err := prs.Merge(context.Background(), "org/api", n, "squash")
	require.Error(t, err)
	p, _ := e.gh.PR("org/api", n)
	require.False(t, p.Merged, "a failed merger leaves the pull request open")
	fail = false
	require.NoError(t, prs.Merge(context.Background(), "org/api", n, "squash"))
	require.Equal(t, []string{"h>main:squash", "h>main:squash"}, seen)
	m := e.gh.AddPR("org/api", "g", "main", "t")
	e.gh.MergePR("org/api", m, fake.User{Login: "alice"})
	p, _ = e.gh.PR("org/api", m)
	require.True(t, p.Merged)
}

// TestOrcCommentIsBot: orc posting with a person's token (no bot_login):
// its own comments carry the marker tag and count as a bot, the person's
// comments by the same account stay human; on issues and pull requests.
func TestOrcCommentIsBot(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t) // the client authenticates as "my-bot", unknown to the differ
	d := github.NewDiffer("")
	is := e.gh.AddIssue("org/api", "Greeting", "Say hello.")
	pr := e.gh.AddPR("org/api", "a", "main", "pr")
	for kind, n := range map[string]int{github.KindIssue: is, github.KindPR: pr} {
		ref := core.EntityRef{Source: "github", Kind: kind, ID: "org/api#" + itoa(n)}
		first, err := e.source().Fetch(ctx, ref)
		require.NoError(t, err)
		_, err = github.NewComments(e.c).Upsert(ctx, core.CommentSpec{Target: ref.ID, Marker: "i1/ask/1", Body: "questions"})
		require.NoError(t, err)
		e.gh.AddComment("org/api", n, fake.User{Login: "my-bot"}, "answer")
		second, err := e.source().Fetch(ctx, ref)
		require.NoError(t, err)
		evs, err := d.Diff(&first, second)
		require.NoError(t, err)
		require.Len(t, evs, 2, ref.Kind)
		require.Equal(t, core.Actor{Login: "my-bot", Bot: true}, evs[0].Actor, "%s: the marker tag marks orc's comment", ref.Kind)
		require.Equal(t, core.Actor{Login: "my-bot"}, evs[1].Actor, "%s: the same account without the tag is human", ref.Kind)
	}
}

func TestIssueClosed(t *testing.T) {
	ref := core.EntityRef{Source: "github", Kind: "issue", ID: "org/api#1"}
	closeBy := func(t *testing.T, u fake.User) core.Event {
		e := newEnv(t)
		d := github.NewDiffer("my-bot")
		n := e.gh.AddIssue("org/api", "T", "B")
		first, err := e.source().Fetch(context.Background(), ref)
		require.NoError(t, err)
		e.clock.Advance(time.Minute)
		e.gh.CloseIssue("org/api", n, u)
		second, err := e.source().Fetch(context.Background(), ref)
		require.NoError(t, err)
		evs, err := d.Diff(&first, second)
		require.NoError(t, err)
		require.Equal(t, []string{"github.issue_closed"}, types(evs))
		require.Equal(t, "github:org/api#1:github.issue_closed:closed@2026-01-01T12:01:00Z", evs[0].DedupeKey)
		require.Equal(t, map[string]any{"repo": "org/api", "number": 1, "issue": "org/api#1", "title": "T", "description": "B"}, evs[0].Data)
		return evs[0]
	}
	// author: humans matches a non-bot, trusted actor (events.Matches)
	human := func(a core.Actor) bool { return !a.Bot && !a.Untrusted }
	person := closeBy(t, fake.User{Login: "alice"})
	require.Equal(t, "alice", person.Actor.Login)
	require.True(t, human(person.Actor))
	for name, u := range map[string]fake.User{"bot_login": {Login: "my-bot"}, "bot account": {Login: "app[bot]", Bot: true}, "missing": {}} {
		ev := closeBy(t, u)
		require.True(t, ev.Actor.Bot, name)
		require.False(t, human(ev.Actor), name)
	}

	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddIssue("org/api", "T", "B")
	e.gh.CloseIssue("org/api", n, fake.User{Login: "alice"})
	closed, err := e.source().Fetch(context.Background(), ref)
	require.NoError(t, err)
	evs, err := d.Diff(nil, closed)
	require.NoError(t, err)
	require.Empty(t, evs, "first read is a baseline")
	e.gh.ReopenIssue("org/api", n)
	reopened, err := e.source().Fetch(context.Background(), ref)
	require.NoError(t, err)
	evs, err = d.Diff(&closed, reopened)
	require.NoError(t, err)
	require.Empty(t, evs, "reopen emits nothing")
}

func TestIssueLabelRemoved(t *testing.T) {
	e := newEnv(t)
	d := github.NewDiffer("my-bot")
	n := e.gh.AddIssue("org/api", "t", "b")
	ref := core.EntityRef{Source: "github", Kind: "issue", ID: "org/api#1"}
	fetch := func() core.EntitySnapshot {
		t.Helper()
		s, err := e.source().Fetch(context.Background(), ref)
		require.NoError(t, err)
		return s
	}
	diff := func(prev *core.EntitySnapshot, cur core.EntitySnapshot) []core.Event {
		t.Helper()
		evs, err := d.Diff(prev, cur)
		require.NoError(t, err)
		return evs
	}
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "spike")
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "keep")
	e.gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "again")
	first := fetch()
	require.Equal(t, []string{"github.issue_label_added", "github.issue_label_added", "github.issue_label_added"}, types(diff(nil, first)), "the first read gives no removal")

	e.clock.Advance(time.Minute)
	e.gh.RemoveLabel("org/api", n, "spike", fake.User{Login: "bob"})
	e.gh.RemoveLabel("org/api", n, "again", fake.User{Login: "bob"})
	e.gh.AddLabel("org/api", n, fake.User{Login: "carol"}, "again")
	second := fetch()
	evs := diff(&first, second)
	require.Equal(t, []string{"github.issue_label_removed"}, types(evs), "a re-added label is not a removal")
	require.Equal(t, "spike", evs[0].Data["label"])
	require.Equal(t, core.Actor{Login: "bob"}, evs[0].Actor)
	require.Equal(t, "github:org/api#1:github.issue_label_removed:spike@2026-01-01T12:01:00Z", evs[0].DedupeKey)
	require.Equal(t, evs[0].DedupeKey, diff(&first, fetch())[0].DedupeKey, "a second fetch of the same snapshot time dedupes")

	// a removal by the bot is a bot's
	e.clock.Advance(time.Minute)
	_, err := github.NewPullRequests(e.c).Ensure(context.Background(), core.PullRequestSpec{Repo: "org/api", Head: "h", Base: "main", Title: "x"})
	require.NoError(t, err)
	e.gh.RemoveLabel("org/api", n, "keep", fake.User{Login: "my-bot", Bot: true})
	evs = diff(&second, fetch())
	require.Equal(t, []string{"github.issue_label_removed"}, types(evs))
	require.True(t, evs[0].Actor.Bot)
}
