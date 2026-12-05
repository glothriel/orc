//go:build integration

package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/store/sqlite"
)

func open(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "orc.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestContracts(t *testing.T) {
	t.Run("definitions", func(t *testing.T) {
		contracttest.RunDefinitionStore(t, func(t *testing.T) core.DefinitionStore { return open(t).Definitions() })
	})
	t.Run("workflow runs", func(t *testing.T) {
		contracttest.RunWorkflowRunStore(t, func(t *testing.T) contracttest.WorkflowRunStore { return open(t).WorkflowRuns() })
	})
	t.Run("node runs", func(t *testing.T) {
		contracttest.RunNodeRunStore(t, func(t *testing.T) core.NodeRunStore { return open(t).NodeRuns() })
	})
	t.Run("maps", func(t *testing.T) {
		contracttest.RunMapStore(t, func(t *testing.T) core.MapStore { return open(t).Maps() })
	})
	t.Run("jobs", func(t *testing.T) {
		contracttest.RunJobStore(t, func(t *testing.T) core.JobStore { return open(t).Jobs() })
	})
	t.Run("job events", func(t *testing.T) {
		contracttest.RunJobEventStore(t, func(t *testing.T) core.JobEventStore { return open(t).JobEvents() })
	})
	t.Run("affinity", func(t *testing.T) {
		contracttest.RunAffinityStore(t, func(t *testing.T) core.AffinityStore { return open(t).Affinity() })
	})
	t.Run("snapshots", func(t *testing.T) {
		contracttest.RunSnapshotStore(t, func(t *testing.T) core.SnapshotStore { return open(t).Snapshots() })
	})
	t.Run("inbox", func(t *testing.T) {
		contracttest.RunInbox(t, func(t *testing.T) core.Inbox { return open(t).Inbox() })
	})
	t.Run("subscriptions", func(t *testing.T) {
		contracttest.RunSubscriptionStore(t, func(t *testing.T) core.SubscriptionStore { return open(t).Subscriptions() })
	})
	t.Run("cursors", func(t *testing.T) {
		contracttest.RunCursorStore(t, func(t *testing.T) core.CursorStore { return open(t).Cursors() })
	})
	t.Run("chats", func(t *testing.T) {
		contracttest.RunChatStore(t, func(t *testing.T) core.ChatStore { return open(t).Chats() })
	})
}

func TestReopenKeepsDataAndMigrationsOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orc.db")
	db, err := sqlite.Open(ctx, path)
	require.NoError(t, err)
	require.NoError(t, db.Definitions().Put(ctx, core.Definition{Name: "a", Hash: "h"}))
	require.NoError(t, db.Close())
	db, err = sqlite.Open(ctx, path)
	require.NoError(t, err)
	def, err := db.Definitions().Latest(ctx, "a")
	require.NoError(t, err)
	require.Equal(t, "h", def.Hash)
	require.NoError(t, db.Close())
}

func TestOpenErrors(t *testing.T) {
	_, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "missing", "dir", "orc.db"))
	require.Error(t, err)
	require.Error(t, sqlite.Migrate(context.Background(), filepath.Join(t.TempDir(), "x.db"), fstest.MapFS{"migrations/0001_bad.sql": {Data: []byte("NOT SQL")}}))
}
