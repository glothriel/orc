package contracttest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// WorkflowRunStore is the union needed by the workflow run store battery.
type WorkflowRunStore interface {
	core.WorkflowRunReader
	core.WorkflowRunWriter
	core.WorkflowRunArchiveWriter
}

// RunWorkflowStore runs the WorkflowStore battery.
func RunWorkflowStore(t *testing.T, newStore func(t *testing.T) core.WorkflowStore) {
	t.Helper()
	ctx := context.Background()
	t.Run("get unknown", func(t *testing.T) {
		_, err := newStore(t).Get(ctx, "nope")
		require.ErrorIs(t, err, core.ErrNotFound)
		_, err = newStore(t).Latest(ctx, "nope")
		require.ErrorIs(t, err, core.ErrNotFound)
	})
	t.Run("put get latest", func(t *testing.T) {
		s := newStore(t)
		v1 := core.Workflow{Name: "a", Hash: "h1", Version: 1, Nodes: []core.NodeSpec{{ID: "x", Type: "end"}}}
		v2 := core.Workflow{Name: "a", Hash: "h2", Version: 1, Vars: map[string]any{"k": "v"}}
		require.NoError(t, s.Put(ctx, v1))
		require.NoError(t, s.Put(ctx, v2))
		got, err := s.Get(ctx, "h1")
		require.NoError(t, err)
		require.Equal(t, "x", got.Nodes[0].ID)
		latest, err := s.Latest(ctx, "a")
		require.NoError(t, err)
		require.Equal(t, "h2", latest.Hash)
		require.Equal(t, "v", latest.Vars["k"])
		require.NoError(t, s.Put(ctx, v1), "put is idempotent")
	})
}

// RunWorkflowRunStore runs the WorkflowRunReader/WorkflowRunWriter battery.
func RunWorkflowRunStore(t *testing.T, newStore func(t *testing.T) WorkflowRunStore) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("set archived", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Create(ctx, core.WorkflowRun{ID: "a", Status: core.WorkflowRunSuccess, CreatedAt: at}))
		require.NoError(t, s.Create(ctx, core.WorkflowRun{ID: "b", Status: core.WorkflowRunSuccess, CreatedAt: at}))
		got, err := s.Get(ctx, "a")
		require.NoError(t, err)
		require.False(t, got.Archived)
		require.ErrorIs(t, s.SetArchived(ctx, []string{"a", "nope"}, true), core.ErrNotFound)
		got, _ = s.Get(ctx, "a")
		require.False(t, got.Archived, "all or none")
		require.NoError(t, s.SetArchived(ctx, []string{"a", "b"}, true))
		for _, id := range []string{"a", "b"} {
			got, err = s.Get(ctx, id)
			require.NoError(t, err)
			require.True(t, got.Archived)
			require.True(t, got.UpdatedAt.Equal(at), "UpdatedAt kept")
		}
		require.NoError(t, s.SetArchived(ctx, []string{"a"}, false))
		got, _ = s.Get(ctx, "a")
		require.False(t, got.Archived)
	})
	t.Run("create is idempotent", func(t *testing.T) {
		s := newStore(t)
		inst := core.WorkflowRun{ID: "i1", WorkflowName: "d", Status: core.WorkflowRunRunning, Subject: "s", CreatedAt: at}
		require.NoError(t, s.Create(ctx, inst))
		inst.Subject = "other"
		require.NoError(t, s.Create(ctx, inst))
		got, err := s.Get(ctx, "i1")
		require.NoError(t, err)
		require.Equal(t, "s", got.Subject)
		_, err = s.Get(ctx, "nope")
		require.ErrorIs(t, err, core.ErrNotFound)
	})
	t.Run("sandbox owner round trip", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Create(ctx, core.WorkflowRun{ID: "c", ParentID: "p", SandboxRunID: "p", Status: core.WorkflowRunRunning, CreatedAt: at}))
		require.NoError(t, s.Create(ctx, core.WorkflowRun{ID: "p", Status: core.WorkflowRunRunning, CreatedAt: at}))
		got, err := s.Get(ctx, "c")
		require.NoError(t, err)
		require.Equal(t, "p", got.SandboxRunID)
		require.Equal(t, "p", got.SandboxOwner())
		got, err = s.Get(ctx, "p")
		require.NoError(t, err)
		require.Empty(t, got.SandboxRunID)
		require.Equal(t, "p", got.SandboxOwner())
	})
	t.Run("state", func(t *testing.T) {
		s := newStore(t)
		require.ErrorIs(t, s.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "nope"}), core.ErrNotFound)
		require.NoError(t, s.Create(ctx, core.WorkflowRun{ID: "i1", Status: core.WorkflowRunRunning, CreatedAt: at}))
		_, err := s.State(ctx, "i1")
		require.ErrorIs(t, err, core.ErrNotFound)
		st := core.WorkflowRunState{WorkflowRunID: "i1", Node: "a", Steps: 2, Vars: map[string]any{"x": 1.0}}
		require.NoError(t, s.SaveState(ctx, st))
		st.Steps = 3
		st.Pending = []core.Event{{Type: "github.pr_merged", DedupeKey: "k", At: at, WorkflowRun: "i1", Data: map[string]any{"pr": "org/api#1"}}}
		require.NoError(t, s.SaveState(ctx, st))
		got, err := s.State(ctx, "i1")
		require.NoError(t, err)
		require.Equal(t, 3, got.Steps)
		require.InDelta(t, 1.0, got.Vars["x"], 0)
		require.Len(t, got.Pending, 1)
		require.Equal(t, "k", got.Pending[0].DedupeKey)
		require.True(t, got.Pending[0].At.Equal(at))
		require.Equal(t, "i1", got.Pending[0].WorkflowRun)
	})
	t.Run("finish list active", func(t *testing.T) {
		s := newStore(t)
		for _, inst := range []core.WorkflowRun{
			{ID: "a", WorkflowName: "d", Subject: "s1", Status: core.WorkflowRunRunning, CreatedAt: at},
			{ID: "b", WorkflowName: "d", Subject: "s1", Status: core.WorkflowRunRunning, CreatedAt: at},
			{ID: "c", WorkflowName: "d", Subject: "s2", Status: core.WorkflowRunRunning, CreatedAt: at},
			{ID: "a/m/k", WorkflowName: "t", ParentID: "a", Status: core.WorkflowRunRunning, CreatedAt: at},
		} {
			require.NoError(t, s.Create(ctx, inst))
		}
		require.ErrorIs(t, s.Finish(ctx, "nope", core.WorkflowRunEnd{}), core.ErrNotFound)
		require.NoError(t, s.Finish(ctx, "b", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, Output: map[string]any{"o": "v"}, At: at.Add(time.Hour)}))
		got, err := s.Get(ctx, "b")
		require.NoError(t, err)
		require.Equal(t, core.WorkflowRunSuccess, got.Status)
		require.Equal(t, "v", got.Output["o"])
		require.True(t, got.UpdatedAt.Equal(at.Add(time.Hour)))

		active, err := s.Active(ctx, "d", "s1")
		require.NoError(t, err)
		require.Len(t, active, 1)
		require.Equal(t, "a", active[0].ID)

		tests := []struct {
			name string
			f    core.WorkflowRunFilter
			want []string
		}{
			{"all", core.WorkflowRunFilter{}, []string{"a", "a/m/k", "b", "c"}},
			{"roots", core.WorkflowRunFilter{RootsOnly: true}, []string{"a", "b", "c"}},
			{"children", core.WorkflowRunFilter{ChildrenOnly: true}, []string{"a/m/k"}},
			{"parent", core.WorkflowRunFilter{ParentID: "a"}, []string{"a/m/k"}},
			{"status", core.WorkflowRunFilter{Status: core.WorkflowRunSuccess}, []string{"b"}},
			{"workflow", core.WorkflowRunFilter{Workflow: "t"}, []string{"a/m/k"}},
		}
		for _, tt := range tests {
			list, err := s.List(ctx, tt.f)
			require.NoError(t, err)
			var ids []string
			for _, i := range list {
				ids = append(ids, i.ID)
			}
			require.Equal(t, tt.want, ids, tt.name)
		}
	})
}

// RunNodeRunStore runs the NodeRunStore battery.
func RunNodeRunStore(t *testing.T, newStore func(t *testing.T) core.NodeRunStore) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := newStore(t)
	require.NoError(t, s.Upsert(ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "a", Number: 1, Status: core.NodeRunRunning, StartedAt: at}))
	require.NoError(t, s.Upsert(ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "a", Number: 1, Status: core.NodeRunDone, Port: "ok", StartedAt: at, Output: map[string]any{"x": "y"}}))
	require.NoError(t, s.Upsert(ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "b", Number: 1, Status: core.NodeRunRunning, StartedAt: at.Add(time.Second)}))
	require.NoError(t, s.Upsert(ctx, core.NodeRun{WorkflowRunID: "other", NodeID: "a", Number: 1}))
	runs, err := s.List(ctx, "i")
	require.NoError(t, err)
	require.Len(t, runs, 2)
	require.Equal(t, core.NodeRunDone, runs[0].Status)
	require.Equal(t, "y", runs[0].Output["x"])
	require.Equal(t, "b", runs[1].NodeID)
	empty, err := s.List(ctx, "none")
	require.NoError(t, err)
	require.Empty(t, empty)
}

// RunMapStore runs the MapStore battery.
func RunMapStore(t *testing.T, newStore func(t *testing.T) core.MapStore) {
	t.Helper()
	ctx := context.Background()
	s := newStore(t)
	_, err := s.Get(ctx, "i", "m")
	require.ErrorIs(t, err, core.ErrNotFound)
	exp := core.MapExpansion{WorkflowRunID: "i", NodeID: "m", Run: "task", Items: []core.MapItem{
		{Key: "a", Status: core.MapItemPending, Item: map[string]any{"id": "a"}},
		{Key: "b", Needs: []string{"a"}, Status: core.MapItemPending},
	}}
	require.NoError(t, s.Upsert(ctx, exp))
	exp.Items[0].Status = core.MapItemDone
	exp.Items[0].Output = map[string]any{"pr": 1.0}
	require.NoError(t, s.Upsert(ctx, exp))
	require.NoError(t, s.Upsert(ctx, core.MapExpansion{WorkflowRunID: "i", NodeID: "a-first"}))
	got, err := s.Get(ctx, "i", "m")
	require.NoError(t, err)
	require.Equal(t, core.MapItemDone, got.Items[0].Status)
	require.InDelta(t, 1.0, got.Items[0].Output["pr"], 0)
	require.Equal(t, []string{"a"}, got.Items[1].Needs)
	list, err := s.List(ctx, "i")
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, "a-first", list[0].NodeID)
}
