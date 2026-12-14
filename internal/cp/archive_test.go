package cp_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/store/memory"
)

func TestArchiveService(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	setup := func(rootStatus core.WorkflowRunStatus) (*memory.WorkflowRuns, *cp.ArchiveService) {
		s := memory.NewWorkflowRuns()
		for _, i := range []core.WorkflowRun{
			{ID: "r", Status: rootStatus, CreatedAt: at},
			{ID: "r/m/1", ParentID: "r", Status: core.WorkflowRunSuccess, CreatedAt: at},
			{ID: "r/m/1/n/2", ParentID: "r/m/1", Status: core.WorkflowRunSuccess, CreatedAt: at},
			{ID: "other", Status: core.WorkflowRunSuccess, CreatedAt: at},
		} {
			require.NoError(t, s.Create(ctx, i))
		}
		return s, cp.NewArchiveService(s, s)
	}
	flags := func(s *memory.WorkflowRuns) map[string]bool {
		all, err := s.List(ctx, core.WorkflowRunFilter{})
		require.NoError(t, err)
		m := map[string]bool{}
		for _, i := range all {
			m[i.ID] = i.Archived
		}
		return m
	}
	t.Run("archive and unarchive the tree", func(t *testing.T) {
		s, a := setup(core.WorkflowRunFailed)
		require.NoError(t, a.Archive(ctx, "r"))
		require.Equal(t, map[string]bool{"r": true, "r/m/1": true, "r/m/1/n/2": true, "other": false}, flags(s))
		require.NoError(t, a.Archive(ctx, "r"), "idempotent")
		require.NoError(t, a.Unarchive(ctx, "r"))
		require.Equal(t, map[string]bool{"r": false, "r/m/1": false, "r/m/1/n/2": false, "other": false}, flags(s))
		require.NoError(t, a.Unarchive(ctx, "r"), "idempotent")
	})
	t.Run("running root", func(t *testing.T) {
		s, a := setup(core.WorkflowRunRunning)
		require.ErrorIs(t, a.Archive(ctx, "r"), core.ErrNotArchivable)
		require.False(t, flags(s)["r"])
	})
	t.Run("child", func(t *testing.T) {
		_, a := setup(core.WorkflowRunSuccess)
		require.ErrorIs(t, a.Archive(ctx, "r/m/1"), core.ErrNotArchivable)
		require.ErrorIs(t, a.Unarchive(ctx, "r/m/1"), core.ErrNotArchivable)
	})
	t.Run("unknown", func(t *testing.T) {
		_, a := setup(core.WorkflowRunSuccess)
		require.ErrorIs(t, a.Archive(ctx, "nope"), core.ErrNotFound)
		require.ErrorIs(t, a.Unarchive(ctx, "nope"), core.ErrNotFound)
	})
}
