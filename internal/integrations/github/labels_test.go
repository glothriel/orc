package github_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/github"
)

func TestLabelsEnsure(t *testing.T) {
	ctx := context.Background()

	t.Run("create, repeat and stable colour", func(t *testing.T) {
		e := newEnv(t)
		l := github.NewLabels(e.c, []string{"org/api"})
		require.NoError(t, l.Ensure(ctx, []string{"orc:ready", "orc:done"}))
		got := e.gh.Labels("org/api")
		require.Len(t, got, 2)
		require.Regexp(t, `^[0-9a-f]{6}$`, got["orc:ready"])
		require.NoError(t, l.Ensure(ctx, []string{"orc:ready", "orc:done"}))
		require.Equal(t, got, e.gh.Labels("org/api"))
		// the colour of a name is the same in another repository
		require.NoError(t, github.NewLabels(e.c, []string{"org/web"}).Ensure(ctx, []string{"orc:ready"}))
		require.Equal(t, got["orc:ready"], e.gh.Labels("org/web")["orc:ready"])
	})

	t.Run("existing label is not modified", func(t *testing.T) {
		e := newEnv(t)
		e.gh.SetLabel("org/api", "orc:ready", "123456")
		require.NoError(t, github.NewLabels(e.c, []string{"org/api"}).Ensure(ctx, []string{"orc:ready"}))
		require.Equal(t, "123456", e.gh.Labels("org/api")["orc:ready"])
	})

	t.Run("org expansion", func(t *testing.T) {
		e := newEnv(t)
		e.gh.AddPR("org/api", "h", "main", "t")
		e.gh.SetRepo("org/web", "main", "")
		e.gh.SetRepo("other/x", "main", "")
		require.NoError(t, github.NewLabels(e.c, []string{"org/*"}).Ensure(ctx, []string{"a"}))
		require.Contains(t, e.gh.Labels("org/api"), "a")
		require.Contains(t, e.gh.Labels("org/web"), "a")
		require.Empty(t, e.gh.Labels("other/x"))
	})

	t.Run("errors are joined after everything was tried", func(t *testing.T) {
		e := newEnv(t)
		e.gh.DenyLabels("org/a")
		e.gh.DenyLabels("org/b")
		err := github.NewLabels(e.c, []string{"org/a", "org/b", "org/c"}).Ensure(ctx, []string{"x", "y"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "/repos/org/a/labels")
		require.Contains(t, err.Error(), "/repos/org/b/labels")
		require.Len(t, e.gh.Labels("org/c"), 2)
	})
}
