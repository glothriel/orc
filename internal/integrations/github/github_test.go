package github_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

func t0() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

type env struct {
	clock *sysmem.Clock
	gh    *fake.GitHub
	c     *github.Client
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{clock: sysmem.NewClock(t0()), gh: nil}
	e.gh = fake.New(e.clock, "my-bot", "tok")
	t.Cleanup(e.gh.Close)
	e.c = github.NewClient(e.gh.Server().URL, "tok", nil)
	return e
}

func TestPullRequestsContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunPullRequests(t, func(*testing.T) contracttest.PullRequests { return fake.New(sysmem.NewClock(t0()), "bot", "") })
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunPullRequests(t, func(t *testing.T) contracttest.PullRequests { return github.NewPullRequests(newEnv(t).c) })
	})
}

func TestCommentsContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunComments(t, func(*testing.T) (contracttest.Comments, string) {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			return gh, "org/api#" + itoa(gh.AddPR("org/api", "h", "main", "t"))
		}, "org/api#99")
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunComments(t, func(t *testing.T) (contracttest.Comments, string) {
			e := newEnv(t)
			return github.NewComments(e.c), "org/api#" + itoa(e.gh.AddPR("org/api", "h", "main", "t"))
		}, "org/api#99")
	})
}

func TestClosersContract(t *testing.T) {
	type env struct {
		c                 contracttest.Closers
		openPR, openIssue func() int
		merge             func(n int)
		read              func(n int) (string, []string, string)
	}
	build := func(c contracttest.Closers, gh *fake.GitHub) env {
		return env{c, func() int { return gh.AddPR("org/api", "h", "main", "t") }, func() int { return gh.AddIssue("org/api", "i", "b") },
			func(n int) { gh.MergePR("org/api", n, fake.User{Login: "u"}) },
			func(n int) (string, []string, string) {
				if pr, ok := gh.PR("org/api", n); ok {
					return pr.State, gh.Comments("org/api", n), ""
				}
				is, _ := gh.Issue("org/api", n)
				return is.State, gh.Comments("org/api", n), is.StateReason
			}}
	}
	t.Run("fake", func(t *testing.T) {
		contracttest.RunClosers(t, func(*testing.T) (contracttest.Closers, func() int, func() int, func(int), func(int) (string, []string, string)) {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			e := build(gh.Closer(), gh)
			return e.c, e.openPR, e.openIssue, e.merge, e.read
		})
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunClosers(t, func(t *testing.T) (contracttest.Closers, func() int, func() int, func(int), func(int) (string, []string, string)) {
			x := newEnv(t)
			e := build(github.NewClosers(x.c), x.gh)
			return e.c, e.openPR, e.openIssue, e.merge, e.read
		})
	})
}

func TestIssueLabelsContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunIssueLabels(t, func(*testing.T) (contracttest.IssueLabels, string, int) {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			return gh, "org/api", gh.AddPR("org/api", "h", "main", "t")
		})
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunIssueLabels(t, func(t *testing.T) (contracttest.IssueLabels, string, int) {
			e := newEnv(t)
			return github.NewIssueLabels(e.c), "org/api", e.gh.AddPR("org/api", "h", "main", "t")
		})
	})
}

func TestRepoFilesContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunRepoFiles(t, func(*testing.T) contracttest.RepoFiles {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			gh.SetFile("org/api", ".orc/repo.yaml", "base: main\n")
			gh.SetRepo("org/api", "develop", "API")
			return gh
		})
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunRepoFiles(t, func(t *testing.T) contracttest.RepoFiles {
			e := newEnv(t)
			e.gh.SetFile("org/api", ".orc/repo.yaml", "base: main\n")
			e.gh.SetRepo("org/api", "develop", "API")
			return github.NewRepoFiles(e.c)
		})
	})
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestClientErrors(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	bad := github.NewClient(e.gh.Server().URL, "wrong", nil)
	_, err := github.NewRepoFiles(bad).Read(ctx, "org/api", "main", "x")
	require.ErrorIs(t, err, core.ErrUnauthorized)
	var se *github.StatusError
	require.ErrorAs(t, err, &se)
	require.Contains(t, se.Error(), "401 Bad credentials")
	_, err = github.NewComments(e.c).Upsert(ctx, core.CommentSpec{Target: "nope", Body: "x"})
	require.Error(t, err)
	_, err = github.NewPullRequests(e.c).Ensure(ctx, core.PullRequestSpec{Repo: "org/api", Head: "h"})
	require.Error(t, err, "base is required")
	n := e.gh.AddPR("org/api", "h2", "main", "t")
	e.gh.ClosePR("org/api", n)
	require.Error(t, github.NewPullRequests(e.c).Merge(ctx, "org/api", n, "merge"), "a closed PR is not mergeable")
	down := github.NewClient("http://127.0.0.1:1", "", &http.Client{})
	_, err = github.NewRepoFiles(down).Read(ctx, "org/api", "", "x")
	require.Error(t, err)
}

func TestEnsureLabelsAndMergeMethod(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	pr, err := github.NewPullRequests(e.c).Ensure(ctx, core.PullRequestSpec{Repo: "org/api", Head: "f", Base: "dev", Title: "T", Body: "B", Labels: []string{"orc", "x"}})
	require.NoError(t, err)
	got, ok := e.gh.PR("org/api", pr.Number)
	require.True(t, ok)
	require.Equal(t, []string{"orc", "x"}, got.Labels)
	require.Equal(t, "dev", got.Base)
	require.NoError(t, github.NewPullRequests(e.c).Merge(ctx, "org/api", pr.Number, "squash"))
	got, _ = e.gh.PR("org/api", pr.Number)
	require.Equal(t, "squash", got.Method)
	require.Equal(t, "my-bot", got.MergedBy.Login)
}

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestWebhook(t *testing.T) {
	ctx := context.Background()
	src := github.NewSource(nil, github.Config{WebhookSecret: "s3", Repos: []string{"org/api"}}, sysmem.NewClock(t0()))
	pr := `{"repository":{"full_name":"org/api"},"pull_request":{"number":7}}`
	ic := `{"repository":{"full_name":"org/api"},"issue":{"number":8,"pull_request":{"url":"x"}}}`
	issue := `{"repository":{"full_name":"org/api"},"issue":{"number":9}}`
	other := `{"repository":{"full_name":"org/web"},"pull_request":{"number":7}}`
	want := []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#7"}}
	for _, tc := range []struct {
		name, event, body, sig string
		want                   []core.EntityRef
		err                    error
	}{
		{"pull_request", "pull_request", pr, sign("s3", pr), want, nil},
		{"review", "pull_request_review", pr, sign("s3", pr), want, nil},
		{"review comment", "pull_request_review_comment", pr, sign("s3", pr), want, nil},
		{"issue comment on PR", "issue_comment", ic, sign("s3", ic), []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#8"}}, nil},
		{"issue comment on issue", "issue_comment", issue, sign("s3", issue), []core.EntityRef{{Source: "github", Kind: "issue", ID: "org/api#9"}}, nil},
		{"issues", "issues", issue, sign("s3", issue), []core.EntityRef{{Source: "github", Kind: "issue", ID: "org/api#9"}}, nil},
		{"issues of a PR", "issues", ic, sign("s3", ic), []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/api#8"}}, nil},
		{"issue without number", "issues", pr, sign("s3", pr), nil, nil},
		{"ping", "ping", pr, sign("s3", pr), nil, nil},
		{"other repo", "pull_request", other, sign("s3", other), nil, nil},
		{"bad signature", "pull_request", pr, sign("nope", pr), nil, core.ErrUnauthorized},
		{"no signature", "pull_request", pr, "", nil, core.ErrUnauthorized},
		{"not hex", "pull_request", pr, "sha256=zz", nil, core.ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			h.Set("X-GitHub-Event", tc.event)
			h.Set("X-Hub-Signature-256", tc.sig)
			refs, err := src.Webhook(ctx, h, []byte(tc.body))
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, refs)
		})
	}
	h := http.Header{}
	h.Set("X-Hub-Signature-256", sign("s3", "{"))
	_, err := src.Webhook(ctx, h, []byte("{"))
	require.Error(t, err)
	orgWide := github.NewSource(nil, github.Config{WebhookSecret: "s3", Repos: []string{"org/*"}}, sysmem.NewClock(t0()))
	h.Set("X-GitHub-Event", "pull_request")
	h.Set("X-Hub-Signature-256", sign("s3", other))
	refs, err := orgWide.Webhook(ctx, h, []byte(other))
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "github", Kind: "pr", ID: "org/web#7"}}, refs, "org/* accepts every repository of org")
	noSecret := github.NewSource(nil, github.Config{Repos: []string{"org/api"}}, sysmem.NewClock(t0()))
	h.Set("X-Hub-Signature-256", sign("", pr))
	_, err = noSecret.Webhook(ctx, h, []byte(pr))
	require.ErrorIs(t, err, core.ErrUnauthorized, "webhooks are rejected without a configured secret")
}

func TestBranchesContract(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		contracttest.RunBranches(t, func(*testing.T) (contracttest.Branches, func(string), func(string) bool) {
			gh := fake.New(sysmem.NewClock(t0()), "bot", "")
			return gh, func(b string) { gh.AddBranch("org/api", b) }, func(b string) bool { return gh.HasBranch("org/api", b) }
		})
	})
	t.Run("rest", func(t *testing.T) {
		contracttest.RunBranches(t, func(t *testing.T) (contracttest.Branches, func(string), func(string) bool) {
			x := newEnv(t)
			return github.NewBranches(x.c, func(string, string) bool { return true }), func(b string) { x.gh.AddBranch("org/api", b) }, func(b string) bool { return x.gh.HasBranch("org/api", b) }
		})
	})
}

func TestBranchesRefuse(t *testing.T) {
	x := newEnv(t)
	x.gh.AddBranch("org/api", "main")
	b := github.NewBranches(x.c, func(_, branch string) bool { return branch != "main" })
	before := len(x.gh.Requests())
	require.ErrorIs(t, b.Delete(context.Background(), "org/api", "main"), core.ErrInvalidInput)
	require.ErrorIs(t, b.Delete(context.Background(), "org/api", "main"), core.ErrInvalidInput)
	require.Equal(t, before, len(x.gh.Requests()), "nothing is sent")
	require.True(t, x.gh.HasBranch("org/api", "main"))
}
