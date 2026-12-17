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
	require.ErrorIs(t, r.Register("", 3), core.ErrInvalidWorkflow)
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

func TestNodeRunID(t *testing.T) {
	require.Equal(t, "demo/1/plan/2", core.NodeRunID("demo/1", "plan", 2))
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

func TestChatJobIDs(t *testing.T) {
	id := core.ChatJobID("c1", 3)
	require.Equal(t, "chat/c1/3", id)
	chat, n, ok := core.ChatOfJob(id)
	require.True(t, ok)
	require.Equal(t, "c1", chat)
	require.Equal(t, 3, n)
	for _, bad := range []string{"i/n/1", "chat/", "chat/c1", "chat//1", "chat/c1/x", "chat/c1/0"} {
		_, _, ok := core.ChatOfJob(bad)
		require.False(t, ok, bad)
	}
	require.False(t, core.Chat{}.Running())
	require.True(t, core.Chat{Turns: []core.ChatTurn{{}}}.Running())
	require.False(t, core.Chat{Turns: []core.ChatTurn{{Status: core.JobOK}}}.Running())
}

func TestSandboxOwner(t *testing.T) {
	require.Equal(t, "a", core.WorkflowRun{ID: "a"}.SandboxOwner())
	require.Equal(t, "p", core.WorkflowRun{ID: "a", SandboxRunID: "p"}.SandboxOwner())
	require.Equal(t, "a", core.RunInput{WorkflowRunID: "a"}.SandboxOwner())
	require.Equal(t, "p", core.RunInput{WorkflowRunID: "a", SandboxRunID: "p"}.SandboxOwner())
	require.Equal(t, "a", core.Job{WorkflowRunID: "a"}.SandboxOwner())
	require.Equal(t, "p", core.Job{WorkflowRunID: "a", SandboxRunID: "p"}.SandboxOwner())
}

func TestReservedResultFieldsNameTheWorker(t *testing.T) {
	require.Contains(t, core.ReservedResultFields(), "worker")
	require.NotContains(t, core.ReservedResultFields(), "edge")
	schema := map[string]any{"properties": map[string]any{"worker": map[string]any{}, "x": map[string]any{}}}
	require.Equal(t, []string{"worker"}, core.ReservedFieldsIn(schema))
}

func TestValidPoolName(t *testing.T) {
	require.Equal(t, "heavy", core.PoolHeavy)
	require.Equal(t, "light", core.PoolLight)
	for _, ok := range []string{"heavy", "light", "gpu_1"} {
		require.True(t, core.ValidPoolName(ok), ok)
	}
	for _, bad := range []string{"", "Heavy", "default-light", "1a", "_a"} {
		require.False(t, core.ValidPoolName(bad), bad)
	}
}
