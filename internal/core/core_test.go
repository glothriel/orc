package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestRegistry(t *testing.T) {
	r := core.NewRegistry[int]()
	require.NoError(t, r.Register("b", 2))
	require.NoError(t, r.Register("a", 1))
	require.ErrorIs(t, r.Register("a", 3), core.ErrAlreadyExists)
	require.ErrorIs(t, r.Register("", 3), core.ErrInvalidDefinition)
	v, ok := r.Get("a")
	require.True(t, ok)
	require.Equal(t, 1, v)
	_, ok = r.Get("zz")
	require.False(t, ok)
	require.Equal(t, []string{"a", "b"}, r.Names())
	var lookup core.Lookup[int] = r
	require.Len(t, lookup.Names(), 2)
}

func TestProblemString(t *testing.T) {
	require.Equal(t, "a.yaml:3: bad", core.Problem{File: "a.yaml", Line: 3, Message: "bad"}.String())
}

func TestJobID(t *testing.T) {
	require.Equal(t, "demo/1/plan/2", core.JobID("demo/1", "plan", 2))
}

func TestRepoPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, repo string
		want          bool
	}{
		{"org/api", "org/api", true},
		{"Org/API", "org/api", true},
		{"org/api", "org/web", false},
		{"org/*", "org/web", true},
		{"ORG/*", "org/web", true},
		{"org/*", "other/web", false},
		{"org/*", "org", false},
		{"org/*", "org/", false},
	} {
		require.Equal(t, tc.want, core.MatchRepo(tc.pattern, tc.repo), "%s ~ %s", tc.pattern, tc.repo)
	}
	require.True(t, core.MatchAnyRepo([]string{"a/b", "org/*"}, "org/x"))
	require.False(t, core.MatchAnyRepo(nil, "org/x"))
	for _, ok := range []string{"org/api", "org/*"} {
		require.NoError(t, core.CheckRepoPattern(ok))
	}
	for _, bad := range []string{"", "org", "/api", "org/", "org/a/b", "*/api", "org/a*"} {
		require.Error(t, core.CheckRepoPattern(bad), bad)
	}
}
