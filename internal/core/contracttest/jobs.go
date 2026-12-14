package contracttest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// RunJobStore runs the JobStore battery.
func RunJobStore(t *testing.T, newStore func(t *testing.T) core.JobStore) {
	t.Helper()
	ctx := context.Background()
	s := newStore(t)
	_, err := s.Get(ctx, "nope")
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = s.SetResult(ctx, "nope", core.JobResult{})
	require.ErrorIs(t, err, core.ErrNotFound)

	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j1 := core.Job{ID: "i/a/1", WorkflowRunID: "i", Kind: "shell", Worker: "e1", Params: json.RawMessage(`{"run":"validate"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b", Manifest: "base: x"}}}, CreatedAt: at}
	j2 := core.Job{ID: "i/b/1", WorkflowRunID: "i", Kind: "git.push", Worker: "e1", CreatedAt: at}
	j3 := core.Job{ID: "i/c/1", WorkflowRunID: "i", Kind: "shell", CreatedAt: at}
	for _, j := range []core.Job{j1, j2, j3} {
		require.NoError(t, s.Put(ctx, j))
	}
	got, err := s.Get(ctx, "i/a/1")
	require.NoError(t, err)
	require.JSONEq(t, `{"run":"validate"}`, string(got.Params))
	require.Equal(t, []core.RepoRef{{Repo: "org/api", Branch: "b", Manifest: "base: x"}}, got.Workspace.Repos)

	unfinished, err := s.Unfinished(ctx, "e1")
	require.NoError(t, err)
	require.Len(t, unfinished, 2)
	require.Equal(t, "i/a/1", unfinished[0].ID)
	unassigned, err := s.Unfinished(ctx, "")
	require.NoError(t, err)
	require.Len(t, unassigned, 1)

	stored, err := s.SetResult(ctx, "i/a/1", core.JobResult{Status: core.JobOK, Port: "pass", Output: map[string]any{"exit_code": 0.0}})
	require.NoError(t, err)
	require.True(t, stored)
	stored, err = s.SetResult(ctx, "i/a/1", core.JobResult{Status: core.JobFailed})
	require.NoError(t, err)
	require.False(t, stored, "the first result wins")
	require.NoError(t, s.Put(ctx, j1), "put keeps the result")
	got, err = s.Get(ctx, "i/a/1")
	require.NoError(t, err)
	require.Equal(t, core.JobOK, got.Result.Status)

	j3.Worker = "e2"
	require.NoError(t, s.Put(ctx, j3))
	unfinished, err = s.Unfinished(ctx, "e1")
	require.NoError(t, err)
	require.Len(t, unfinished, 1)
	unfinished, err = s.Unfinished(ctx, "e2")
	require.NoError(t, err)
	require.Len(t, unfinished, 1)
}

// RunJobEventStore runs the JobEventStore battery.
func RunJobEventStore(t *testing.T, newStore func(t *testing.T) core.JobEventStore) {
	t.Helper()
	ctx := context.Background()
	s := newStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for seq := int64(1); seq <= 3; seq++ {
		require.NoError(t, s.Append(ctx, core.JobEvent{JobID: "j", Seq: seq, Kind: "agent_message", Data: json.RawMessage(`{"text":"x"}`), At: at}))
	}
	require.ErrorIs(t, s.Append(ctx, core.JobEvent{JobID: "j", Seq: 3}), core.ErrAlreadyExists)
	require.ErrorIs(t, s.Append(ctx, core.JobEvent{JobID: "j", Seq: 2}), core.ErrAlreadyExists)
	require.NoError(t, s.Append(ctx, core.JobEvent{JobID: "other", Seq: 1}))
	evs, err := s.After(ctx, "j", 1)
	require.NoError(t, err)
	require.Len(t, evs, 2)
	require.Equal(t, int64(2), evs[0].Seq)
	require.JSONEq(t, `{"text":"x"}`, string(evs[0].Data))
	evs, err = s.After(ctx, "none", 0)
	require.NoError(t, err)
	require.Empty(t, evs)
}

// RunAffinityStore runs the AffinityStore battery.
func RunAffinityStore(t *testing.T, newStore func(t *testing.T) core.AffinityStore) {
	t.Helper()
	ctx := context.Background()
	s := newStore(t)
	_, err := s.Get(ctx, "i", "org/api")
	require.ErrorIs(t, err, core.ErrNotFound)
	require.NoError(t, s.Put(ctx, "i", "org/api", "e1"))
	require.NoError(t, s.Put(ctx, "i", "org/api", "e2"))
	e, err := s.Get(ctx, "i", "org/api")
	require.NoError(t, err)
	require.Equal(t, "e2", e)

	workers, err := s.Workers(ctx, "none")
	require.NoError(t, err)
	require.Empty(t, workers)
	require.NoError(t, s.Put(ctx, "i", "org/web", "e1"))
	require.NoError(t, s.Put(ctx, "i", "org/api,org/web", "e2"))
	require.NoError(t, s.Put(ctx, "other", "org/api", "e3"))
	workers, err = s.Workers(ctx, "i")
	require.NoError(t, err)
	require.Equal(t, []string{"e1", "e2"}, workers)
}
