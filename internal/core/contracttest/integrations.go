package contracttest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// PullRequests is the pull request boundary (declared by its consumer,
// nodes) as seen by the battery.
type PullRequests interface {
	Ensure(ctx context.Context, spec core.PullRequestSpec) (core.PullRequest, error)
	Merge(ctx context.Context, repo string, number int, method string) error
}

// Closers is the close boundary.
type Closers interface {
	Close(ctx context.Context, repo string, number int, comment, reason string) error
}

// Comments is the idempotent comment boundary.
type Comments interface {
	Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error)
}

// IssueLabels is the label boundary of issues and pull requests.
type IssueLabels interface {
	List(ctx context.Context, repo string, number int) ([]string, error)
	Add(ctx context.Context, repo string, number int, labels []string) error
	Remove(ctx context.Context, repo string, number int, labels []string) error
}

// RepoFiles is the repository file boundary.
type RepoFiles interface {
	Repo(ctx context.Context, repo string) (core.Repository, error)
	Read(ctx context.Context, repo, ref, path string) ([]byte, error)
}

// RunPullRequests runs the pull request battery on repository org/api.
func RunPullRequests(t *testing.T, newPRs func(t *testing.T) PullRequests) {
	t.Helper()
	ctx := context.Background()
	t.Run("ensure creates then updates", func(t *testing.T) {
		p := newPRs(t)
		spec := core.PullRequestSpec{Repo: "org/api", Head: "feature/ABC-1", Base: "main", Title: "t1", Body: "b1", Labels: []string{"orc"}}
		first, err := p.Ensure(ctx, spec)
		require.NoError(t, err)
		require.Positive(t, first.Number)
		require.NotEmpty(t, first.URL)
		require.Equal(t, "org/api", first.Repo)
		spec.Title = "t2"
		again, err := p.Ensure(ctx, spec)
		require.NoError(t, err)
		require.Equal(t, first.Number, again.Number)
		other, err := p.Ensure(ctx, core.PullRequestSpec{Repo: "org/api", Head: "feature/ABC-2", Base: "main", Title: "x"})
		require.NoError(t, err)
		require.NotEqual(t, first.Number, other.Number)
	})
	t.Run("merge is idempotent", func(t *testing.T) {
		p := newPRs(t)
		pr, err := p.Ensure(ctx, core.PullRequestSpec{Repo: "org/api", Head: "h", Base: "main", Title: "t"})
		require.NoError(t, err)
		require.NoError(t, p.Merge(ctx, "org/api", pr.Number, "squash"))
		require.NoError(t, p.Merge(ctx, "org/api", pr.Number, "squash"))
		require.ErrorIs(t, p.Merge(ctx, "org/api", 999, "merge"), core.ErrNotFound)
	})
}

// RunClosers runs the close battery; newClosers returns the boundary, a
// function that opens a pull request, one that opens an issue, one that
// merges a pull request and one that reads the state of a target, its
// comments and its close reason.
func RunClosers(t *testing.T, newClosers func(t *testing.T) (c Closers, openPR, openIssue func() int, merge func(n int), read func(n int) (state string, comments []string, reason string))) {
	t.Helper()
	ctx := context.Background()
	c, openPR, openIssue, merge, read := newClosers(t)
	const repo = "org/api"
	t.Run("pull request", func(t *testing.T) {
		n := openPR()
		require.NoError(t, c.Close(ctx, repo, n, "bye", "completed"))
		state, comments, _ := read(n)
		require.Equal(t, "closed", state)
		require.Equal(t, []string{"bye"}, comments)
		require.NoError(t, c.Close(ctx, repo, n, "again", "completed"))
		_, comments, _ = read(n)
		require.Equal(t, []string{"bye"}, comments, "a closed pull request gets no comment")
	})
	t.Run("merged pull request", func(t *testing.T) {
		n := openPR()
		merge(n)
		require.NoError(t, c.Close(ctx, repo, n, "late", "not_planned"))
		_, comments, _ := read(n)
		require.Empty(t, comments)
	})
	t.Run("issue", func(t *testing.T) {
		for _, reason := range []string{"not_planned", "completed"} {
			n := openIssue()
			require.NoError(t, c.Close(ctx, repo, n, "", reason))
			state, comments, got := read(n)
			require.Equal(t, "closed", state)
			require.Empty(t, comments, "no comment, none posted")
			require.Equal(t, reason, got)
			require.NoError(t, c.Close(ctx, repo, n, "again", "completed"))
			_, comments, got = read(n)
			require.Empty(t, comments, "a closed issue gets no comment")
			require.Equal(t, reason, got, "a closed issue is not changed")
		}
	})
	t.Run("unknown target", func(t *testing.T) {
		require.ErrorIs(t, c.Close(ctx, repo, 9999, "x", "completed"), core.ErrNotFound)
	})
}

// RunComments runs the comment battery; newComments returns the boundary
// and a target on which comments can be written.
func RunComments(t *testing.T, newComments func(t *testing.T) (Comments, string), unknownTarget string) {
	t.Helper()
	ctx := context.Background()
	c, target := newComments(t)
	first, err := c.Upsert(ctx, core.CommentSpec{Target: target, Marker: "i/n/1", Body: "hello"})
	require.NoError(t, err)
	require.NotEmpty(t, first.ID)
	require.NotEmpty(t, first.URL)
	again, err := c.Upsert(ctx, core.CommentSpec{Target: target, Marker: "i/n/1", Body: "hello again"})
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID, "the marker makes the comment idempotent")
	same, err := c.Upsert(ctx, core.CommentSpec{Target: target, Marker: "i/n/1", Body: "hello again"})
	require.NoError(t, err)
	require.Equal(t, first.ID, same.ID)
	other, err := c.Upsert(ctx, core.CommentSpec{Target: target, Marker: "i/n/2", Body: "hello"})
	require.NoError(t, err)
	require.NotEqual(t, first.ID, other.ID)
	_, err = c.Upsert(ctx, core.CommentSpec{Target: unknownTarget, Marker: "m", Body: "x"})
	require.ErrorIs(t, err, core.ErrNotFound)
}

// RunIssueLabels runs the label battery; newLabels returns the boundary,
// the repository and the number of an existing issue or pull request.
func RunIssueLabels(t *testing.T, newLabels func(t *testing.T) (IssueLabels, string, int)) {
	t.Helper()
	ctx := context.Background()
	l, repo, n := newLabels(t)
	got, err := l.List(ctx, repo, n)
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, l.Add(ctx, repo, n, []string{"a", "orc:stage:x"}))
	require.NoError(t, l.Add(ctx, repo, n, []string{"a"}), "adding a present label is not an error")
	got, err = l.List(ctx, repo, n)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"a", "orc:stage:x"}, got)
	require.NoError(t, l.Remove(ctx, repo, n, []string{"orc:stage:x"}))
	require.NoError(t, l.Remove(ctx, repo, n, []string{"orc:stage:x", "never"}), "removing a missing label is not an error")
	got, err = l.List(ctx, repo, n)
	require.NoError(t, err)
	require.Equal(t, []string{"a"}, got)
	_, err = l.List(ctx, repo, 9999)
	require.ErrorIs(t, err, core.ErrNotFound)
}

// RunRepoFiles runs the repository file battery; newFiles must serve
// .orc/repo.yaml of org/api with content "base: main\n" and org/api
// with default branch "develop" and description "API".
func RunRepoFiles(t *testing.T, newFiles func(t *testing.T) RepoFiles) {
	t.Helper()
	ctx := context.Background()
	f := newFiles(t)
	b, err := f.Read(ctx, "org/api", "", ".orc/repo.yaml")
	require.NoError(t, err)
	require.Equal(t, "base: main\n", string(b))
	_, err = f.Read(ctx, "org/api", "", "missing.txt")
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = f.Read(ctx, "org/other", "", ".orc/repo.yaml")
	require.ErrorIs(t, err, core.ErrNotFound)
	r, err := f.Repo(ctx, "org/api")
	require.NoError(t, err)
	require.Equal(t, core.Repository{DefaultBranch: "develop", Description: "API"}, r)
}

// Branches is the branch deletion boundary.
type Branches interface {
	Delete(ctx context.Context, repo, branch string) error
}

// RunBranches runs the branch battery; newBranches returns the boundary
// (allowing every branch), a function that creates a branch and one that
// tells whether a branch exists.
func RunBranches(t *testing.T, newBranches func(t *testing.T) (b Branches, add func(branch string), exists func(branch string) bool)) {
	t.Helper()
	ctx := context.Background()
	b, add, exists := newBranches(t)
	const repo = "org/api"
	t.Run("existing", func(t *testing.T) {
		add("orc/x")
		add("orc/keep")
		require.NoError(t, b.Delete(ctx, repo, "orc/x"))
		require.False(t, exists("orc/x"))
		require.True(t, exists("orc/keep"))
	})
	t.Run("missing", func(t *testing.T) {
		require.NoError(t, b.Delete(ctx, repo, "orc/never"))
		require.NoError(t, b.Delete(ctx, repo, "orc/x"))
	})
}
