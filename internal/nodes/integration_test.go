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
		Workflow:    core.Workflow{Workspace: ws, Projects: map[string][]string{"ABC": {"org/api", "org/web", "org/docs"}, "BAD": {"org/bad"}}},
		Node:        "n", Number: 2, Prefix: "n#2", Durable: d, Eval: expr.New(0),
		Env: core.EvalEnv{Scope: map[string]any{"input": map[string]any{"title": "Add X", "n": 1}}},
	}
}

func TestGitHubPRExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubPR(f.gh, f.gh, nil, parseManifest)
	ws := map[string]any{"repo": "org/api", "branch": "feature/ABC-1"}
	out, err := typ.Execute(ctx, intCtx(t, "", ws), spec("github.pr", map[string]any{"title": "{{input.title}}", "body": "b", "labels": "orc"}))
	require.NoError(t, err)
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
	_, err = nodes.NewGitHubPR(prs, f.gh, nil, parseManifest).Execute(ctx, intCtx(t, "", ws), spec("github.pr", nil))
	require.ErrorContains(t, err, "api down")
}

func TestGitHubMergeExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	n := f.gh.AddPR("org/api", "h", "develop", "t")
	m := f.gh.AddPR("org/web", "h", "master", "t")
	typ := nodes.NewGitHubMerge(f.gh, f.gh, nil, parseManifest)
	out, err := typ.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.merge", map[string]any{"pr": float64(n)}))
	require.NoError(t, err)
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
	gc := nodes.NewGitHubComment(f.gh)
	out, err := gc.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.comment", map[string]any{"target": "{{input.n}}", "as": "reviewer", "body": "LGTM"}))
	require.NoError(t, err)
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

	jc := nodes.NewJiraComment(f.jira)
	_, err = jc.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.comment", map[string]any{"as": "planner", "body": "Questions?"}))
	require.NoError(t, err)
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

func TestReposCatalogExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewReposCatalog(f.gh, nil, parseManifest)
	out, err := typ.Execute(ctx, intCtx(t, "jira:ABC-12", nil), spec("repos.catalog", nil))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "ABC", out.Output["project"])
	repos := out.Output["repos"].([]any)
	require.Len(t, repos, 3)
	api := repos[0].(map[string]any)
	require.Equal(t, "org/api", api["repo"])
	require.Equal(t, "develop", api["base"])
	require.Equal(t, "API", api["description"])
	require.Equal(t, []any{}, api["setup"])
	web := repos[1].(map[string]any)
	require.Equal(t, map[string]any{"repo": "org/web", "description": "Web shop", "base": "master", "merge": "", "rules": "",
		"setup": []any{}, "validate": []any{}, "interfaces": []any{}}, web, "no manifest: the empty manifest with the repository's defaults")
	docs := repos[2].(map[string]any)
	require.Equal(t, "trunk", docs["base"], "a manifest without base")
	require.Equal(t, "Docs", docs["description"], "the manifest's description wins")

	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("repos.catalog", map[string]any{"project": "NOPE"}))
	require.Error(t, err)
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("repos.catalog", map[string]any{"project": "BAD"}))
	require.Error(t, err)
	files := nodemocks.NewMockRepoFiles(gomock.NewController(t))
	files.EXPECT().Read(gomock.Any(), "org/api", "", ".orc/repo.yaml").Return(nil, errors.New("api down"))
	_, err = nodes.NewReposCatalog(files, nil, parseManifest).Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("repos.catalog", nil))
	require.ErrorContains(t, err, "api down")
	files = nodemocks.NewMockRepoFiles(gomock.NewController(t))
	files.EXPECT().Read(gomock.Any(), "org/api", "", ".orc/repo.yaml").Return(nil, core.ErrNotFound)
	files.EXPECT().Repo(gomock.Any(), "org/api").Return(core.Repository{}, errors.New("repo down"))
	_, err = nodes.NewReposCatalog(files, nil, parseManifest).Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("repos.catalog", nil))
	require.ErrorContains(t, err, "repo down")
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("repos.catalog", map[string]any{"project": "{{nope.x}}"}))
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
	pr := nodes.NewGitHubPR(f.gh, f.gh, central, parseManifest)
	out, err := pr.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api", "branch": "b"}), spec("github.pr", nil))
	require.NoError(t, err)
	require.Equal(t, "main", out.Output["base"])

	n := f.gh.AddPR("org/api", "h", "main", "t")
	_, err = nodes.NewGitHubMerge(f.gh, f.gh, central, parseManifest).Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.merge", map[string]any{"pr": float64(n)}))
	require.NoError(t, err)
	got, _ := f.gh.PR("org/api", n)
	require.Equal(t, "merge", got.Method)

	// without GitHub files: no read of the repository file is needed
	cat := nodes.NewReposCatalog(f.gh, central, parseManifest)
	out, err = cat.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("repos.catalog", nil))
	require.NoError(t, err)
	api := out.Output["repos"].([]any)[0].(map[string]any)
	require.Equal(t, "main", api["base"])
	require.Equal(t, "Central", api["description"])
	web := out.Output["repos"].([]any)[1].(map[string]any)
	require.Equal(t, "master", web["base"], "repositories without a central manifest behave as before")

	// an invalid central file names the repository
	_, err = cat.Execute(ctx, intCtx(t, "jira:BAD-1", nil), spec("repos.catalog", nil))
	require.ErrorContains(t, err, "org/bad")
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
	n := nodes.NewSlackReply(rc)
	out, err := n.Execute(ctx, intCtx(t, "slack:C1:1.5", nil), spec("slack.reply", map[string]any{"as": "planner", "body": "Hi"}))
	require.NoError(t, err)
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
	n := nodes.NewSlackCreateThread(rc)
	out, err := n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.create_thread", map[string]any{"channel": "C9", "as": "planner", "body": "Hi"}))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "C9:1.2", out.Output["thread"])
	require.Equal(t, core.CommentSpec{Target: "C9", Marker: "inst/n/2", Body: "*orc* · planner\n\nHi"}, rc.got[0])
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))
	require.NotEmpty(t, n.Validate(spec("slack.create_thread", map[string]any{"body": "x"}), vc(t)), "channel is required")
	rc.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("slack.create_thread", map[string]any{"channel": "C9", "body": "x"}))
	require.Error(t, err)
}

func TestGitHubNodesDefaultRepository(t *testing.T) {
	ctx := context.Background()
	rw := func(r string) map[string]any { return map[string]any{"repo": r, "branch": "b-" + r[4:], "from": "f"} }
	for name, tc := range map[string]struct {
		ws       map[string]any
		repo     string // "" = no default
		head     string
		base     string
		noBranch bool
	}{
		"repo/branch/from":      {map[string]any{"repo": "org/api", "branch": "b", "from": "f"}, "org/api", "b", "f", false},
		"repo/branch, manifest": {map[string]any{"repo": "org/api", "branch": "b"}, "org/api", "b", "develop", false},
		"one writable entry":    {map[string]any{"repos": []any{rw("org/api")}}, "org/api", "b-api", "f", false},
		"entry among read-only": {map[string]any{"repos": []any{"org/web", rw("org/api"), map[string]any{"repo": "org/docs", "mode": "read-only"}}}, "org/api", "b-api", "f", false},
		"repo plus read-only":   {map[string]any{"repo": "org/api", "branch": "b", "repos": []any{"org/web"}}, "org/api", "b", "develop", false},
		"no branch":             {map[string]any{"repo": "org/api"}, "org/api", "", "", true},
		"workspace read-only":   {map[string]any{"mode": "read-only", "repo": "org/api", "branch": "b"}, "", "", "", false},
		"zero writable":         {map[string]any{"repos": []any{"org/api"}}, "", "", "", false},
		"two writable":          {map[string]any{"repos": []any{rw("org/api"), rw("org/web")}}, "", "", "", false},
		"repo plus writable":    {map[string]any{"repo": "org/api", "branch": "b", "repos": []any{rw("org/web")}}, "", "", "", false},
		"malformed skipped":     {map[string]any{"repos": []any{rw("org/api"), 3, map[string]any{"repo": 1}}}, "org/api", "b-api", "f", false},
	} {
		f := newIntFixture()
		pr := nodes.NewGitHubPR(f.gh, f.gh, nil, parseManifest)
		out, err := pr.Execute(ctx, intCtx(t, "", tc.ws), spec("github.pr", nil))
		if tc.repo == "" || tc.noBranch {
			require.Error(t, err, name)
		} else {
			require.NoError(t, err, name)
			require.Equal(t, tc.repo, out.Output["repo"], name)
			require.Equal(t, tc.base, out.Output["base"], name)
			p, _ := f.gh.PR(tc.repo, 1)
			require.Equal(t, tc.head, p.Head, name)
		}

		n := f.gh.AddPR("org/api", "h", "main", "t")
		lbl := nodes.NewGitHubLabels(f.gh)
		_, err = lbl.Execute(ctx, intCtx(t, "", tc.ws), spec("github.labels", map[string]any{"pr": n, "add": "x"}))
		switch tc.repo {
		case "":
			require.Error(t, err, name)
		case "org/api":
			require.NoError(t, err, name)
		}
	}
}

func TestGitHubCloseExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubClose(f.gh.Closer())
	run := func(attrs map[string]any) (core.Outcome, error) {
		return typ.Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.close", attrs))
	}

	open := f.gh.AddPR("org/api", "h", "main", "t")
	out, err := run(map[string]any{"pr": float64(open), "comment": "bye"})
	require.NoError(t, err)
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
	_, err = nodes.NewGitHubClose(closer).Execute(ctx, intCtx(t, "", map[string]any{"repo": "org/api"}), spec("github.close", map[string]any{"pr": 5, "comment": "c"}))
	require.ErrorContains(t, err, "comment failed")
}

func TestGitHubBranchDeleteExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	typ := nodes.NewGitHubBranchDelete(f.gh)
	run := func(attrs map[string]any) (core.Outcome, error) {
		return typ.Execute(ctx, intCtx(t, "", map[string]any{"input": map[string]any{"b": "orc/x"}}), spec("github.branch.delete", attrs))
	}
	f.gh.AddBranch("org/api", "orc/x")
	out, err := run(map[string]any{"repo": "org/api", "branch": "orc/x"})
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.False(t, f.gh.HasBranch("org/api", "orc/x"))
	out, err = run(map[string]any{"repo": "org/api", "branch": "orc/x"})
	require.NoError(t, err, "a missing branch is done")
	require.Equal(t, "done", out.Port)

	_, err = run(map[string]any{"repo": "org/api", "branch": ""})
	require.Error(t, err)

	br := nodemocks.NewMockBranches(gomock.NewController(t))
	br.EXPECT().Delete(gomock.Any(), "org/api", "main").Return(fmt.Errorf("%w: not allowed", core.ErrInvalidInput))
	_, err = nodes.NewGitHubBranchDelete(br).Execute(ctx, intCtx(t, "", nil), spec("github.branch.delete", map[string]any{"repo": "org/api", "branch": "main"}))
	require.ErrorIs(t, err, core.ErrInvalidInput)
}
