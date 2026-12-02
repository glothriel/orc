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

// Comments is the idempotent comment boundary.
type Comments interface {
	Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error)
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
