//go:build integration

package dbos_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	durabledbos "orc/internal/durable/dbos"
)

type oldStep struct{ Edge string }
type newStep struct{ Worker string }

// startParked starts one workflow run per entry of steps (run id to the value
// of its first step) on one host, then closes the host once every run has
// recorded its step while waiting, so their records stay unfinished.
func startParked(t *testing.T, dir string, steps map[string]any) {
	t.Helper()
	ctx := context.Background()
	parked := make(map[string]chan struct{}, len(steps))
	for id := range steps {
		parked[id] = make(chan struct{})
	}
	h := newHost(t, dir, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if err := d.Step(ctx, "a", func(context.Context) (any, error) { return steps[in.WorkflowRunID], nil }, nil); err != nil {
			return err
		}
		close(parked[in.WorkflowRunID])
		_, err := d.Recv(ctx, "never", 0, nil)
		return err
	})
	for id := range steps {
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: id}))
	}
	for _, ch := range parked {
		<-ch
	}
	require.NoError(t, h.Close(ctx))
}

func TestMigrateWorkerKeysResumes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	startParked(t, dir, map[string]any{"w": oldStep{Edge: "e1"}})
	url := "sqlite:" + filepath.Join(dir, "dbos.db")

	require.NoError(t, durabledbos.MigrateWorkerKeys(ctx, url))
	require.NoError(t, durabledbos.MigrateWorkerKeys(ctx, url)) // idempotent

	got := make(chan newStep, 1)
	h := newHost(t, dir, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		var out newStep
		if err := d.Step(ctx, "a", func(context.Context) (any, error) { return newStep{Worker: "fresh"}, nil }, &out); err != nil {
			return err
		}
		got <- out
		return nil
	})
	require.Equal(t, newStep{Worker: "e1"}, <-got) // replayed, rewritten record
	require.NoError(t, h.Wait(ctx, "w"))
}

func TestMigrateWorkerKeysRefusesUnreadable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	startParked(t, dir, map[string]any{"good": oldStep{Edge: "e1"}, "broken": oldStep{Edge: "e2"}})
	path := filepath.Join(dir, "dbos.db")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	res, err := db.Exec(`UPDATE operation_outputs SET output = '!not base64!' WHERE workflow_uuid = 'broken' AND function_id = 0`)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n, "the UPDATE must corrupt exactly the record of step a of broken")
	require.NoError(t, db.Close())

	err = durabledbos.MigrateWorkerKeys(ctx, "sqlite:"+path)
	require.ErrorIs(t, err, durabledbos.ErrUnreadableRecords)
	require.ErrorContains(t, err, "broken")
	require.NotContains(t, err.Error(), "good")
}

func TestMigrateWorkerKeysMissingTables(t *testing.T) {
	require.NoError(t, durabledbos.MigrateWorkerKeys(context.Background(), "sqlite:"+filepath.Join(t.TempDir(), "dbos.db")))
}
