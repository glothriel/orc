//go:build integration

package sqlite_test

import (
	"context"
	"database/sql"
	"os"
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
	t.Run("workflows", func(t *testing.T) {
		contracttest.RunWorkflowStore(t, func(t *testing.T) core.WorkflowStore { return open(t).Workflows() })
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
	require.NoError(t, db.Workflows().Put(ctx, core.Workflow{Name: "a", Hash: "h"}))
	require.NoError(t, db.Close())
	db, err = sqlite.Open(ctx, path)
	require.NoError(t, err)
	def, err := db.Workflows().Latest(ctx, "a")
	require.NoError(t, err)
	require.Equal(t, "h", def.Hash)
	require.NoError(t, db.Close())
}

func TestOpenErrors(t *testing.T) {
	_, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "missing", "dir", "orc.db"))
	require.Error(t, err)
	require.Error(t, sqlite.Migrate(context.Background(), filepath.Join(t.TempDir(), "x.db"), fstest.MapFS{"migrations/0001_bad.sql": {Data: []byte("NOT SQL")}}))
}

func TestMigrationShellRenamesCheckJobsAndOutput(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orc.db")
	// a database as it was before 0004: migrations 0001-0003 applied, old rows in
	before := fstest.MapFS{}
	files, err := filepath.Glob("migrations/000[123]_*.sql")
	require.NoError(t, err)
	require.Len(t, files, 3)
	for _, f := range files {
		body, err := os.ReadFile(f)
		require.NoError(t, err)
		before[f] = &fstest.MapFile{Data: body}
	}
	require.NoError(t, sqlite.Migrate(ctx, path, before))
	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO jobs (id, edge, finished, data) VALUES ('i/a/1', 'e1', 0, '{"ID":"i/a/1","Edge":"e1","Kind":"check"}')`,
		`INSERT INTO jobs (id, edge, finished, data) VALUES ('i/b/1', 'e1', 0, '{"ID":"i/b/1","Edge":"e1","Kind":"agent"}')`,
		`INSERT INTO job_events (job_id, seq, data) VALUES ('i/a/1', 1, '{"JobID":"i/a/1","Seq":1,"Kind":"check_output","Data":{"exit_code":0}}')`,
		`INSERT INTO job_events (job_id, seq, data) VALUES ('i/a/1', 2, '{"JobID":"i/a/1","Seq":2,"Kind":"message","Data":{}}')`,
	} {
		_, err = raw.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	require.NoError(t, raw.Close())

	db, err := sqlite.Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	unfinished, err := db.Jobs().Unfinished(ctx, "e1")
	require.NoError(t, err)
	require.Len(t, unfinished, 2)
	require.Equal(t, "shell", unfinished[0].Kind)
	require.Equal(t, "agent", unfinished[1].Kind)
	events, err := db.JobEvents().After(ctx, "i/a/1", 0)
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, "shell_output", events[0].Kind)
	require.Equal(t, "message", events[1].Kind)
}

func TestMigrationWorkersRenamesColumnsAndKeys(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orc.db")
	// a database at version 4: migrations 0001-0004 applied, rows in the old forms
	before := fstest.MapFS{}
	files, err := filepath.Glob("migrations/000[1234]_*.sql")
	require.NoError(t, err)
	require.Len(t, files, 4)
	for _, f := range files {
		body, err := os.ReadFile(f)
		require.NoError(t, err)
		before[f] = &fstest.MapFile{Data: body}
	}
	require.NoError(t, sqlite.Migrate(ctx, path, before))
	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO jobs (id, edge, finished, data) VALUES ('i/a/1', 'e1', 0, '{"ID":"i/a/1","Edge":"e1","Kind":"agent","Result":{"Edge":"e1","Output":{"edge":"e1","summary":"s"}}}')`,
		`INSERT INTO jobs (id, edge, finished, data) VALUES ('i/b/1', 'e2', 0, '{"ID":"i/b/1","Edge":"e2","Kind":"shell"}')`,
		`INSERT INTO affinity (workflow_run_id, repo, edge) VALUES ('i', 'org/r', 'e1')`,
		`INSERT INTO node_runs (workflow_run_id, node_id, number, started_at, data) VALUES ('i', 'a', 1, '2026-01-01T00:00:00Z', '{"NodeID":"a","Edge":"e1","Output":{"edge":"e1","summary":"s"}}')`,
		`INSERT INTO node_runs (workflow_run_id, node_id, number, started_at, data) VALUES ('i', 'b', 1, '2026-01-01T00:00:00Z', '{"NodeID":"b","Output":{"x":1}}')`,
		`INSERT INTO chats (id, workflow_run_id, updated_at, data) VALUES ('c1', 'i', '2026-01-01T00:00:00Z', '{"ID":"c1","Edge":"e1"}')`,
		`INSERT INTO workflow_run_states (workflow_run_id, data) VALUES ('i', '{"Outputs":{"a":{"edge":"e1","summary":"s"},"b":{"x":1}}}')`,
	} {
		_, err = raw.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())

	db, err := sqlite.Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	jobs, err := db.Jobs().Unfinished(ctx, "e1")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, "e1", jobs[0].Worker)
	require.Equal(t, "e1", jobs[0].Result.Worker)
	require.Equal(t, "e1", jobs[0].Result.Output["worker"])
	require.NotContains(t, jobs[0].Result.Output, "edge")
	require.Equal(t, "s", jobs[0].Result.Output["summary"])
	workers, err := db.Affinity().Workers(ctx, "i")
	require.NoError(t, err)
	require.Equal(t, []string{"e1"}, workers)
	runs, err := db.NodeRuns().List(ctx, "i")
	require.NoError(t, err)
	require.Len(t, runs, 2)
	require.Equal(t, "e1", runs[0].Worker)
	require.Equal(t, "e1", runs[0].Output["worker"])
	require.NotContains(t, runs[0].Output, "edge")
	require.Equal(t, map[string]any{"x": float64(1)}, runs[1].Output)
	chat, err := db.Chats().Get(ctx, "c1")
	require.NoError(t, err)
	require.Equal(t, "e1", chat.Worker)
	st, err := db.WorkflowRuns().State(ctx, "i")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"worker": "e1", "summary": "s"}, st.Outputs["a"])
	require.Equal(t, map[string]any{"x": float64(1)}, st.Outputs["b"])
}

func TestMigrationGrantEventKeys(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orc.db")
	// a database at version 6, with grant events in the old and the new forms
	before := fstest.MapFS{}
	files, err := filepath.Glob("migrations/000[1-6]_*.sql")
	require.NoError(t, err)
	require.Len(t, files, 6)
	for _, f := range files {
		body, err := os.ReadFile(f)
		require.NoError(t, err)
		before[f] = &fstest.MapFile{Data: body}
	}
	require.NoError(t, sqlite.Migrate(ctx, path, before))
	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO job_events (job_id, seq, data) VALUES ('j', 1, '{"JobID":"j","Seq":1,"Kind":"grant","Data":{"egress":{"github":{"read":["o/r"]}},"capabilities":["jira.comment"]}}')`,
		`INSERT INTO job_events (job_id, seq, data) VALUES ('j', 2, '{"JobID":"j","Seq":2,"Kind":"grant","Data":{"access":{"anthropic":{}},"tools":["a.b"]}}')`,
		`INSERT INTO job_events (job_id, seq, data) VALUES ('j', 3, '{"JobID":"j","Seq":3,"Kind":"grant","Data":{"egress":{"old":{}},"access":{"new":{}},"capabilities":["old"],"tools":["new"]}}')`,
		`INSERT INTO job_events (job_id, seq, data) VALUES ('j', 4, '{"JobID":"j","Seq":4,"Kind":"message","Data":{"egress":{"x":{}},"capabilities":["y"]}}')`,
	} {
		_, err = raw.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}
	require.NoError(t, raw.Close())

	db, err := sqlite.Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	events, err := db.JobEvents().After(ctx, "j", 0)
	require.NoError(t, err)
	require.Len(t, events, 4)
	require.JSONEq(t, `{"access":{"github":{"read":["o/r"]}},"tools":["jira.comment"]}`, string(events[0].Data))
	require.JSONEq(t, `{"access":{"anthropic":{}},"tools":["a.b"]}`, string(events[1].Data))
	require.JSONEq(t, `{"access":{"new":{}},"tools":["new"]}`, string(events[2].Data))
	require.JSONEq(t, `{"egress":{"x":{}},"capabilities":["y"]}`, string(events[3].Data))
}

// TestSynchronousFull holds several connections opened with the DSN of Open
// at once (Open itself keeps one) and reads the pragma on each.
func TestSynchronousFull(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", sqlite.DSN(filepath.Join(t.TempDir(), "orc.db")))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	for range 4 {
		conn, err := db.Conn(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		var v int
		require.NoError(t, conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&v))
		require.Equal(t, 2, v)
	}
}
