package contracttest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// RunChatStore runs the ChatStore battery.
func RunChatStore(t *testing.T, newStore func(t *testing.T) core.ChatStore) {
	t.Helper()
	ctx := context.Background()
	s := newStore(t)
	_, err := s.Get(ctx, "nope")
	require.ErrorIs(t, err, core.ErrNotFound)
	list, err := s.List(ctx, "")
	require.NoError(t, err)
	require.Empty(t, list)

	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := core.Chat{ID: "a", WorkflowRunID: "i", Node: "plan", Number: 2, SourceJobID: "i/plan/2", SnapshotSessionID: "snap",
		Worker: "e", Agent: "claude", CreatedBy: "admin", CreatedAt: at, UpdatedAt: at,
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b", ReadOnly: true, Manifest: "base: x"}}}}
	b := core.Chat{ID: "b", WorkflowRunID: "j", Node: "dev", Number: 1, CreatedAt: at, UpdatedAt: at.Add(time.Minute)}
	require.NoError(t, s.Put(ctx, a))
	require.NoError(t, s.Put(ctx, b))
	got, err := s.Get(ctx, "a")
	require.NoError(t, err)
	require.Equal(t, a, got)

	// a new turn moves a to the top
	a.Turns = append(a.Turns, core.ChatTurn{JobID: core.ChatJobID("a", 1), Text: "why?", At: at.Add(2 * time.Minute)})
	a.SessionID, a.UpdatedAt = "chat-session", at.Add(2*time.Minute)
	require.NoError(t, s.Put(ctx, a))
	got, err = s.Get(ctx, "a")
	require.NoError(t, err)
	require.Equal(t, a, got)
	require.True(t, got.Running())

	list, err = s.List(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, chatIDs(list))
	list, err = s.List(ctx, "j")
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, chatIDs(list))
	list, err = s.List(ctx, "other")
	require.NoError(t, err)
	require.Empty(t, list)
}

func chatIDs(list []core.Chat) []string {
	out := []string{}
	for _, c := range list {
		out = append(out, c.ID)
	}
	return out
}
