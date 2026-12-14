package nodes_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/expr"
	ghfake "orc/internal/integrations/github/fake"
	jirafake "orc/internal/integrations/jira/fake"
	"orc/internal/nodes"
	nodemocks "orc/internal/nodes/mocks"
)

// parseManifest is a tiny stand-in for dsl.ParseManifest: "key: value" lines.
func parseManifest(src []byte) (core.RepoManifest, error) {
	m := core.RepoManifest{}
	for _, line := range strings.Split(string(src), "\n") {
		k, v, _ := strings.Cut(line, ":")
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "base":
			m.Base = v
		case "merge":
			m.Merge = v
		case "description":
			m.Description = v
		case "bad":
			return m, errors.New("bad manifest")
		}
	}
	return m, nil
}

type intFixture struct {
	gh   *ghfake.GitHub
	jira *jirafake.Jira
}

func newIntFixture() *intFixture {
	clock := fixedClock{}
	f := &intFixture{gh: ghfake.New(clock, "my-bot", ""), jira: jirafake.New(clock, "bot-id", "", "")}
	f.gh.SetFile("org/api", ".orc/repo.yaml", "description: API\nbase: develop\nmerge: rebase\n")
	f.gh.SetFile("org/bad", ".orc/repo.yaml", "bad: x\n")
	f.gh.SetFile("org/docs", ".orc/repo.yaml", "description: Docs\n")
	f.gh.SetRepo("org/docs", "trunk", "from GitHub")
	f.gh.SetRepo("org/web", "master", "Web shop") // no manifest
	f.jira.AddIssue("ABC-1", "To Do")
	return f
}

type fixedClock struct{}

func (fixedClock) Now() time.Time                       { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
func (fixedClock) After(time.Duration) <-chan time.Time { return nil }

func intCtx(t *testing.T, subject string, ws map[string]any) core.ExecContext {
	t.Helper()
	d := mocks.NewMockDurable(gomock.NewController(t))
	passThrough(d)
	return core.ExecContext{
		WorkflowRun: core.RunInput{WorkflowRunID: "inst", Subject: subject},
		Workflow:    core.Workflow{Workspace: ws},
		Node:        "n", Number: 2, Prefix: "n#2", Durable: d, Eval: expr.New(0),
		Env: core.EvalEnv{Scope: map[string]any{"input": map[string]any{"title": "Add X", "n": 1}}},
	}
}

func TestGitHubPRExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubPR(ghdef("github.pr"), f.gh, f.gh, nil, parseManifest)
	ws := map[string]any{"repo": "org/api", "branch": "feature/ABC-1"}
	out, err := typ.Execute(ctx, intCtx(t, "", ws), spec("github.pr", map[string]any{"title": "{{input.title}}", "body": "b", "labels": "orc"}))
	require.NoError(t, err)
	declared(t, ghdef("github.pr"), out.Output)
	require.Equal(t, "done", out.Port)
	require.InDelta(t, 1, out.Output["pr"], 0)
	require.Equal(t, "develop", out.Output["base"], "base from the manifest")
	require.Contains(t, out.Output["url"], "org/api/pull/1")
	pr, _ := f.gh.PR("org/api", 1)
	require.Equal(t, "Add X", pr.Title)
	require.Equal(t, []string{"orc"}, pr.Labels)

	ws["from"] = "feature/base"
	out, err = typ.Execute(ctx, intCtx(t, "", ws), spec("github.pr", map[string]any{"labels": []any{"a", "b"}}))
	require.NoError(t, err)
	require.InDelta(t, 1, out.Output["pr"], 0, "the open PR of the branch is updated")
	pr, _ = f.gh.PR("org/api", 1)
	require.Equal(t, "feature/base", pr.Base)
	require.Equal(t, "feature/ABC-1", pr.Title, "title defaults to the head branch")

	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.pr", map[string]any{"repo": "org/web", "head": "x"}))
	require.NoError(t, err)
	require.Equal(t, "master", out.Output["base"], "no manifest: the default branch")
	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.pr", map[string]any{"repo": "org/docs", "head": "x"}))
	require.NoError(t, err)
	require.Equal(t, "trunk", out.Output["base"], "a manifest without base: the default branch")

	for name, tc := range map[string]struct {
		ws    map[string]any
		attrs map[string]any
	}{
		"no repo":      {nil, map[string]any{"title": "t"}},
		"bad labels":   {ws, map[string]any{"labels": map[string]any{"a": 1}}},
		"bad manifest": {nil, map[string]any{"repo": "org/bad", "head": "h"}},
		"render error": {ws, map[string]any{"title": "{{nope.x}}"}},
	} {
		_, err := typ.Execute(ctx, intCtx(t, "", tc.ws), spec("github.pr", tc.attrs))
		require.Error(t, err, name)
	}
	prs := nodemocks.NewMockPullRequests(gomock.NewController(t))
	prs.EXPECT().Ensure(gomock.Any(), gomock.Any()).Return(core.PullRequest{}, errors.New("api down"))
	_, err = nodes.NewGitHubPR(ghdef("github.pr"), prs, f.gh, nil, parseManifest).Execute(ctx, intCtx(t, "", ws), spec("github.pr", nil))
	require.ErrorContains(t, err, "api down")
}

func TestGitHubMergeExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	n := f.gh.AddPR("org/api", "h", "develop", "t")
	m := f.gh.AddPR("org/web", "h", "master", "t")
	typ := nodes.NewGitHubMerge(ghdef("github.merge"), f.gh, f.gh, nil, parseManifest)
	out, err := typ.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.merge", map[string]any{"pr": float64(n)}))
	require.NoError(t, err)
	declared(t, ghdef("github.merge"), out.Output)
	require.Equal(t, "done", out.Port)
	pr, _ := f.gh.PR("org/api", n)
	require.Equal(t, "rebase", pr.Method, "method from the manifest")
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.merge", map[string]any{"pr": fmt.Sprintf("org/web#%d", m), "method": "merge"}))
	require.NoError(t, err)
	pr, _ = f.gh.PR("org/web", m)
	require.Equal(t, "merge", pr.Method)
	m2 := f.gh.AddPR("org/web", "h2", "master", "t")
	_, err = typ.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/web"}), spec("github.merge", map[string]any{"pr": fmt.Sprintf("#%d", m2)}))
	require.NoError(t, err)
	pr, _ = f.gh.PR("org/web", m2)
	require.Equal(t, "squash", pr.Method, "no manifest merge: squash")

	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.merge", map[string]any{"pr": 3}))
	require.Error(t, err, "a number needs workspace.repo")
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.merge", map[string]any{"pr": "org/api#99"}))
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.merge", map[string]any{"pr": "org/bad#1"}))
	require.Error(t, err)
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.merge", map[string]any{"pr": "{{nope.x}}"}))
	require.Error(t, err)
}

func TestCommentExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	n := f.gh.AddPR("org/api", "h", "main", "t")
	gc := nodes.NewGitHubComment(ghdef("github.comment"), f.gh)
	out, err := gc.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.comment", map[string]any{"target": "{{input.n}}", "as": "reviewer", "body": "LGTM"}))
	require.NoError(t, err)
	declared(t, ghdef("github.comment"), out.Output)
	require.Equal(t, "done", out.Port)
	require.NotEmpty(t, out.Output["url"])
	_, err = gc.Execute(ctx, intCtx(t, "", nil), spec("github.comment", map[string]any{"target": fmt.Sprintf("org/api#%d", n), "body": "LGTM 2"}))
	require.NoError(t, err)
	bodies := f.gh.Comments("org/api", n)
	require.Len(t, bodies, 1, "the same node number writes one comment")
	require.True(t, strings.HasPrefix(bodies[0], "LGTM 2"), bodies[0])
	require.Contains(t, bodies[0], "orc:inst/n/2")
	_, err = gc.Execute(ctx, intCtx(t, "", nil), spec("github.comment", map[string]any{"target": "x", "body": "b"}))
	require.Error(t, err)
	_, err = gc.Execute(ctx, intCtx(t, "", nil), spec("github.comment", map[string]any{"target": "{{nope.x}}", "body": "b"}))
	require.Error(t, err)

	jc := nodes.NewJiraComment(jdef("jira.comment"), f.jira)
	out, err = jc.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.comment", map[string]any{"as": "planner", "body": "Questions?"}))
	require.NoError(t, err)
	declared(t, jdef("jira.comment"), out.Output)
	is, _ := f.jira.Issue("ABC-1")
	require.Equal(t, "> **orc** · planner\n\nQuestions?", is.Comments[0].Text, "role banner")
	_, err = jc.Execute(ctx, intCtx(t, "", nil), spec("jira.comment", map[string]any{"issue": "ABC-1", "body": "x"}))
	require.NoError(t, err)
	is, _ = f.jira.Issue("ABC-1")
	require.Len(t, is.Comments, 1)
	_, err = jc.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("jira.comment", map[string]any{"body": "x"}))
	require.Error(t, err, "no issue")
	_, err = jc.Execute(ctx, intCtx(t, "", nil), spec("jira.comment", map[string]any{"issue": "ABC-9", "body": "x"}))
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = jc.Execute(ctx, intCtx(t, "", nil), spec("jira.comment", map[string]any{"body": "{{nope.x}}"}))
	require.Error(t, err)
}

type centralStub map[string]string

func (c centralStub) Read(_ context.Context, repo string) ([]byte, bool, error) {
	s, ok := c[repo]
	return []byte(s), ok, nil
}

func TestCentralManifestFirst(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	central := centralStub{"org/api": "base: main\nmerge: merge\ndescription: Central\n", "org/bad": "bad: x\n"}

	// the central manifest wins over the repository file
	pr := nodes.NewGitHubPR(ghdef("github.pr"), f.gh, f.gh, central, parseManifest)
	out, err := pr.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api", "branch": "b"}), spec("github.pr", nil))
	require.NoError(t, err)
	declared(t, ghdef("github.pr"), out.Output)
	require.Equal(t, "main", out.Output["base"])

	n := f.gh.AddPR("org/api", "h", "main", "t")
	_, err = nodes.NewGitHubMerge(ghdef("github.merge"), f.gh, f.gh, central, parseManifest).Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.merge", map[string]any{"pr": float64(n)}))
	require.NoError(t, err)
	got, _ := f.gh.PR("org/api", n)
	require.Equal(t, "merge", got.Method)
}

type recordComments struct {
	got []core.CommentSpec
	err error
}

func (r *recordComments) Upsert(_ context.Context, s core.CommentSpec) (core.Comment, error) {
	r.got = append(r.got, s)
	return core.Comment{ID: "1.2", URL: "u"}, r.err
}

func TestSlackReplyExecute(t *testing.T) {
	ctx := context.Background()
	rc := &recordComments{}
	n := nodes.NewSlackReply(sldef("slack.reply"), rc)
	out, err := n.Execute(ctx, intCtx(t, "slack:C1:1.5", nil), spec("slack.reply", map[string]any{"as": "planner", "body": "Hi"}))
	require.NoError(t, err)
	declared(t, sldef("slack.reply"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "1.2", out.Output["id"])
	require.Equal(t, core.CommentSpec{Target: "C1:1.5", Marker: "inst/n/2", Body: "*orc* · planner\n\nHi"}, rc.got[0])
	_, err = n.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("slack.reply", map[string]any{"thread": "slack:C2:9.9", "body": "x"}))
	require.NoError(t, err)
	require.Equal(t, "C2:9.9", rc.got[1].Target)
	require.Equal(t, "x", rc.got[1].Body)
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.reply", map[string]any{"body": "x"}))
	require.Error(t, err, "no thread")
	rc.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "slack:C1:1.5", nil), spec("slack.reply", map[string]any{"body": "x"}))
	require.Error(t, err)
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))
}

func TestSlackCreateThreadExecute(t *testing.T) {
	ctx := context.Background()
	rc := &recordComments{}
	n := nodes.NewSlackCreateThread(sldef("slack.create_thread"), rc)
	out, err := n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.create_thread", map[string]any{"channel": "C9", "as": "planner", "body": "Hi"}))
	require.NoError(t, err)
	declared(t, sldef("slack.create_thread"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "C9:1.2", out.Output["thread"])
	require.Equal(t, core.CommentSpec{Target: "C9", Marker: "inst/n/2", Body: "*orc* · planner\n\nHi"}, rc.got[0])
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))
	require.NotEmpty(t, n.Validate(spec("slack.create_thread", map[string]any{"body": "x"}), vc(t)), "channel is required")
	rc.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.create_thread", map[string]any{"channel": "C9", "body": "x"}))
	require.Error(t, err)
}

func TestGitHubCloseExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubClose(ghdef("github.close"), f.gh.Closer())
	run := func(attrs map[string]any) (core.Outcome, error) {
		return typ.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.close", attrs))
	}

	open := f.gh.AddPR("org/api", "h", "main", "t")
	out, err := run(map[string]any{"pr": float64(open), "comment": "bye"})
	require.NoError(t, err)
	declared(t, ghdef("github.close"), out.Output)
	require.Equal(t, "done", out.Port)
	pr, _ := f.gh.PR("org/api", open)
	require.Equal(t, "closed", pr.State)
	require.Equal(t, []string{"bye"}, f.gh.Comments("org/api", open))

	_, err = run(map[string]any{"pr": float64(open), "comment": "again"})
	require.NoError(t, err)
	require.Equal(t, []string{"bye"}, f.gh.Comments("org/api", open), "a closed pull request gets no comment")

	merged := f.gh.AddPR("org/api", "h2", "main", "t")
	f.gh.MergePR("org/api", merged, ghfake.User{Login: "u"})
	_, err = run(map[string]any{"pr": fmt.Sprintf("#%d", merged), "comment": "late"})
	require.NoError(t, err)
	pr, _ = f.gh.PR("org/api", merged)
	require.True(t, pr.Merged)
	require.Empty(t, f.gh.Comments("org/api", merged))

	i1 := f.gh.AddIssue("org/api", "i", "b")
	_, err = run(map[string]any{"pr": fmt.Sprintf("org/api#%d", i1)})
	require.NoError(t, err)
	is, _ := f.gh.Issue("org/api", i1)
	require.Equal(t, "closed", is.State)
	require.Equal(t, "not_planned", is.StateReason)
	i2 := f.gh.AddIssue("org/api", "i", "b")
	_, err = run(map[string]any{"pr": float64(i2), "reason": "completed"})
	require.NoError(t, err)
	is, _ = f.gh.Issue("org/api", i2)
	require.Equal(t, "completed", is.StateReason)

	i3 := f.gh.AddIssue("org/api", "i", "b")
	_, err = run(map[string]any{"pr": float64(i3), "reason": "bogus", "comment": "x"})
	require.Error(t, err)
	is, _ = f.gh.Issue("org/api", i3)
	require.Equal(t, "open", is.State)
	require.Empty(t, f.gh.Comments("org/api", i3))

	_, err = run(map[string]any{"pr": "org/api#99"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.close", map[string]any{"pr": 3}))
	require.Error(t, err, "a number needs workspace.repo")

	closer := nodemocks.NewMockCloser(gomock.NewController(t))
	closer.EXPECT().Close(gomock.Any(), "org/api", 5, "c", "not_planned").Return(errors.New("comment failed"))
	_, err = nodes.NewGitHubClose(ghdef("github.close"), closer).Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.close", map[string]any{"pr": 5, "comment": "c"}))
	require.ErrorContains(t, err, "comment failed")
}

func TestGitHubBranchDeleteExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubBranchDelete(ghdef("github.branch.delete"), f.gh)
	run := func(attrs map[string]any) (core.Outcome, error) {
		return typ.Execute(ctx, intCtx(t, "", map[string]any{"input": map[string]any{"b": "orc/x"}}), spec("github.branch.delete", attrs))
	}
	f.gh.AddBranch("org/api", "orc/x")
	out, err := run(map[string]any{"repo": "org/api", "branch": "orc/x"})
	require.NoError(t, err)
	declared(t, ghdef("github.branch.delete"), out.Output)
	require.Equal(t, "done", out.Port)
	require.False(t, f.gh.HasBranch("org/api", "orc/x"))
	out, err = run(map[string]any{"repo": "org/api", "branch": "orc/x"})
	require.NoError(t, err, "a missing branch is done")
	require.Equal(t, "done", out.Port)

	_, err = run(map[string]any{"repo": "org/api", "branch": ""})
	require.Error(t, err)

	br := nodemocks.NewMockBranches(gomock.NewController(t))
	br.EXPECT().Delete(gomock.Any(), "org/api", "main").Return(fmt.Errorf("%w: not allowed", core.ErrInvalidInput))
	_, err = nodes.NewGitHubBranchDelete(ghdef("github.branch.delete"), br).Execute(ctx, intCtx(t, "", nil), spec("github.branch.delete", map[string]any{"repo": "org/api", "branch": "main"}))
	require.ErrorIs(t, err, core.ErrInvalidInput)
}

type recordReactions struct {
	got [][3]string
	err error
}

func (r *recordReactions) React(_ context.Context, message, remove, add string) error {
	r.got = append(r.got, [3]string{message, remove, add})
	return r.err
}

func TestSlackReact(t *testing.T) {
	ctx := context.Background()
	rr := &recordReactions{}
	n := nodes.NewSlackReact(sldef("slack.react"), rr)
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))

	attrs := func(kv ...string) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	require.Empty(t, n.Validate(spec("slack.react", attrs("message", "C1:1.5", "add", "eyes")), vc(t)))
	require.Empty(t, n.Validate(spec("slack.react", attrs("message", "C1:1.5", "remove", "eyes", "add", "{{ x }}")), vc(t)))
	require.NotEmpty(t, n.Validate(spec("slack.react", attrs("add", "eyes")), vc(t)), "message")
	require.NotEmpty(t, n.Validate(spec("slack.react", attrs("message", "C1:1.5")), vc(t)), "neither")
	require.NotEmpty(t, n.Validate(spec("slack.react", attrs("message", "C1:1.5", "add", "eyes", "remove", ":eyes:")), vc(t)), "equal")
	ws := spec("slack.react", attrs("message", "C1:1.5", "add", "eyes"))
	ws.Workspace = map[string]any{"path": "x"}
	require.NotEmpty(t, n.Validate(ws, vc(t)), "workspace")
	sb := spec("slack.react", attrs("message", "C1:1.5", "add", "eyes"))
	sb.Sandbox = map[string]any{"image": "x"}
	require.NotEmpty(t, n.Validate(sb, vc(t)), "sandbox")

	out, err := n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.react", attrs("message", "C1:1.5", "remove", ":eyes:", "add", "white_check_mark")))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.Equal(t, [3]string{"C1:1.5", "eyes", "white_check_mark"}, rr.got[0])
	rr.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.react", attrs("message", "C1:1.5", "add", "eyes")))
	require.ErrorContains(t, err, "boom")
}

func TestDiscordReact(t *testing.T) {
	ctx := context.Background()
	rr := &recordReactions{}
	n := nodes.NewDiscordReact(dcdef("discord.react"), rr)
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))

	attrs := func(kv ...string) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	require.Empty(t, n.Validate(spec("discord.react", attrs("message", "1:2", "add", "👀")), vc(t)))
	require.Empty(t, n.Validate(spec("discord.react", attrs("message", "1:2", "remove", "👀", "add", "{{ x }}")), vc(t)))
	require.Empty(t, n.Validate(spec("discord.react", attrs("message", "1:2", "remove", "a:1", "add", "a:2")), vc(t)))
	require.NotEmpty(t, n.Validate(spec("discord.react", attrs("add", "👀")), vc(t)), "message")
	require.NotEmpty(t, n.Validate(spec("discord.react", attrs("message", "1:2")), vc(t)), "neither")
	require.NotEmpty(t, n.Validate(spec("discord.react", attrs("message", "1:2", "add", "👀", "remove", "👀")), vc(t)), "equal")
	ws := spec("discord.react", attrs("message", "1:2", "add", "👀"))
	ws.Workspace = map[string]any{"path": "x"}
	require.NotEmpty(t, n.Validate(ws, vc(t)), "workspace")
	sb := spec("discord.react", attrs("message", "1:2", "add", "👀"))
	sb.Sandbox = map[string]any{"image": "x"}
	require.NotEmpty(t, n.Validate(sb, vc(t)), "sandbox")

	out, err := n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("discord.react", attrs("message", "1:2", "remove", "👀", "add", "ok:77")))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.Equal(t, [3]string{"1:2", "👀", "ok:77"}, rr.got[0])
	rr.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("discord.react", attrs("message", "1:2", "add", "👀")))
	require.ErrorContains(t, err, "boom")
}

func TestReviewReplyExecute(t *testing.T) {
	ctx := context.Background()
	rr := nodemocks.NewMockReviewReplies(gomock.NewController(t))
	n := nodes.NewGitHubReviewReply(ghdef("github.review_reply"), rr)
	ws := map[string]any{"repo": "org/api"}

	rr.EXPECT().Reply(gomock.Any(), core.ReviewReplySpec{Target: "org/api#1", CommentID: 77, Marker: "inst/n/2", Body: "> **orc** · developer\n\nFixed"}).
		Return(core.Comment{ID: "9", URL: "u"}, nil).Times(2)
	for _, id := range []any{"77", 77} { // numeric string and number
		out, err := n.Execute(ctx, intCtx(t, "", ws), spec("github.review_reply", map[string]any{"target": "{{input.n}}", "comment_id": id, "as": "developer", "body": "Fixed"}))
		require.NoError(t, err)
		require.Equal(t, "done", out.Port)
		require.Equal(t, map[string]any{"id": "9", "url": "u"}, out.Output)
		declared(t, ghdef("github.review_reply"), out.Output)
	}

	// an error of the boundary names the cause
	rr.EXPECT().Reply(gomock.Any(), gomock.Any()).Return(core.Comment{}, fmt.Errorf("pull request org/api#1 is closed: %w", core.ErrNotFound))
	_, err := n.Execute(ctx, intCtx(t, "", ws), spec("github.review_reply", map[string]any{"target": "1", "comment_id": 5, "body": "x"}))
	require.ErrorContains(t, err, "closed")
	require.ErrorContains(t, err, "review comment 5")

	// bad input never reaches the boundary
	for name, attrs := range map[string]map[string]any{
		"empty body":     {"target": "1", "comment_id": 5, "body": "{{input.none}}"},
		"blank body":     {"target": "1", "comment_id": 5, "body": "  "},
		"bad comment id": {"target": "1", "comment_id": "abc", "body": "x"},
		"bad target":     {"target": "x", "comment_id": 5, "body": "x"},
	} {
		_, err := n.Execute(ctx, intCtx(t, "", ws), spec("github.review_reply", attrs))
		require.Error(t, err, name)
	}

	// validation
	probs := n.Validate(spec("github.review_reply", map[string]any{"as": "x"}), vc(t))
	require.Len(t, probs, 3, "target, comment_id and body are required")
	require.Empty(t, n.Validate(spec("github.review_reply", map[string]any{"target": "1", "comment_id": 5, "body": "x"}), vc(t)))
}
