package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"orc/internal/core"
)

// Workflows returns the core.WorkflowStore.
func (d *DB) Workflows() *Workflows { return &Workflows{d: d} }

// WorkflowRuns returns the core.WorkflowRunReader and core.WorkflowRunWriter.
func (d *DB) WorkflowRuns() *WorkflowRuns { return &WorkflowRuns{d: d} }

// NodeRuns returns the core.NodeRunStore.
func (d *DB) NodeRuns() *NodeRuns { return &NodeRuns{d: d} }

// Maps returns the core.MapStore.
func (d *DB) Maps() *Maps { return &Maps{d: d} }

// Jobs returns the core.JobStore.
func (d *DB) Jobs() *Jobs { return &Jobs{d: d} }

// JobEvents returns the core.JobEventStore.
func (d *DB) JobEvents() *JobEvents { return &JobEvents{d: d} }

// Affinity returns the core.AffinityStore.
func (d *DB) Affinity() *Affinity { return &Affinity{d: d} }

// Workflows is the SQLite core.WorkflowStore.
type Workflows struct{ d *DB }

// Put stores a workflow; the latest put of a name wins.
func (s *Workflows) Put(ctx context.Context, def core.Workflow) error {
	data, err := encode(def)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put workflow",
		`INSERT INTO workflows (hash, name, data) VALUES (?, ?, ?)
		 ON CONFLICT (hash) DO UPDATE SET seq = (SELECT MAX(seq) + 1 FROM workflows), data = excluded.data`,
		def.Hash, def.Name, data)
}

// Get returns a workflow by hash.
func (s *Workflows) Get(ctx context.Context, hash string) (core.Workflow, error) {
	return one[core.Workflow](s.d.db.QueryRowContext(ctx, `SELECT data FROM workflows WHERE hash = ?`, hash), "workflow "+hash)
}

// Latest returns the most recently stored workflow with a name.
func (s *Workflows) Latest(ctx context.Context, name string) (core.Workflow, error) {
	return one[core.Workflow](s.d.db.QueryRowContext(ctx,
		`SELECT data FROM workflows WHERE name = ? ORDER BY seq DESC LIMIT 1`, name), "workflow "+name)
}

// WorkflowRuns is the SQLite core.WorkflowRunReader and core.WorkflowRunWriter.
type WorkflowRuns struct{ d *DB }

// Create stores a workflow run; an existing ID is left unchanged.
func (s *WorkflowRuns) Create(ctx context.Context, inst core.WorkflowRun) error {
	if inst.UpdatedAt.IsZero() {
		inst.UpdatedAt = inst.CreatedAt
	}
	data, err := encode(inst)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "create workflow run",
		`INSERT INTO workflow_runs (id, workflow, parent_id, subject, status, data) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO NOTHING`,
		inst.ID, inst.WorkflowName, inst.ParentID, inst.Subject, string(inst.Status), data)
}

// SaveState replaces the state of a workflow run.
func (s *WorkflowRuns) SaveState(ctx context.Context, st core.WorkflowRunState) error {
	if _, err := s.Get(ctx, st.WorkflowRunID); err != nil {
		return err
	}
	data, err := encode(st)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "save state",
		`INSERT INTO workflow_run_states (workflow_run_id, data) VALUES (?, ?)
		 ON CONFLICT (workflow_run_id) DO UPDATE SET data = excluded.data`, st.WorkflowRunID, data)
}

// Finish records the end of a workflow run.
func (s *WorkflowRuns) Finish(ctx context.Context, id string, end core.WorkflowRunEnd) error {
	inst, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	inst.Status, inst.Output, inst.Error, inst.UpdatedAt = end.Status, end.Output, end.Error, end.At
	data, err := encode(inst)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "finish workflow run", `UPDATE workflow_runs SET status = ?, data = ? WHERE id = ?`, string(inst.Status), data, id)
}

// SetArchived sets the archived flag of the workflow runs in one transaction.
func (s *WorkflowRuns) SetArchived(ctx context.Context, ids []string, archived bool) error {
	tx, err := s.d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("archive workflow runs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT data FROM workflow_runs WHERE id = ?`, id).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("workflow run %s: %w", id, core.ErrNotFound)
			}
			return fmt.Errorf("archive workflow runs: %w", err)
		}
		var inst core.WorkflowRun
		if err := json.Unmarshal(raw, &inst); err != nil {
			return fmt.Errorf("archive workflow runs: decode %s: %w", id, err)
		}
		inst.Archived = archived
		data, err := encode(inst)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_runs SET data = ? WHERE id = ?`, data, id); err != nil {
			return fmt.Errorf("archive workflow runs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("archive workflow runs: %w", err)
	}
	return nil
}

// Get returns a workflow run.
func (s *WorkflowRuns) Get(ctx context.Context, id string) (core.WorkflowRun, error) {
	return one[core.WorkflowRun](s.d.db.QueryRowContext(ctx, `SELECT data FROM workflow_runs WHERE id = ?`, id), "workflow run "+id)
}

// State returns the last saved state of a workflow run.
func (s *WorkflowRuns) State(ctx context.Context, id string) (core.WorkflowRunState, error) {
	return one[core.WorkflowRunState](s.d.db.QueryRowContext(ctx, `SELECT data FROM workflow_run_states WHERE workflow_run_id = ?`, id), "state "+id)
}

// List returns workflow runs matching the filter, ordered by ID.
func (s *WorkflowRuns) List(ctx context.Context, f core.WorkflowRunFilter) ([]core.WorkflowRun, error) {
	q := `SELECT data FROM workflow_runs WHERE 1 = 1`
	var args []any
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, string(f.Status))
	}
	if f.Workflow != "" {
		q += ` AND workflow = ?`
		args = append(args, f.Workflow)
	}
	if f.ParentID != "" {
		q += ` AND parent_id = ?`
		args = append(args, f.ParentID)
	}
	if f.RootsOnly {
		q += ` AND parent_id = ''`
	}
	if f.ChildrenOnly {
		q += ` AND parent_id != ''`
	}
	q += ` ORDER BY id`
	rows, err := s.d.db.QueryContext(ctx, q, args...)
	return many[core.WorkflowRun](rows, err)
}

// Active returns running workflow runs of a workflow for a subject.
func (s *WorkflowRuns) Active(ctx context.Context, workflow, subject string) ([]core.WorkflowRun, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT data FROM workflow_runs WHERE workflow = ? AND subject = ? AND status = ? ORDER BY id`,
		workflow, subject, string(core.WorkflowRunRunning))
	return many[core.WorkflowRun](rows, err)
}

// ClaimLock is the SQLite core.WorkflowRunLocker: one upsert, so concurrent
// claims of a key give one winner.
func (s *WorkflowRuns) ClaimLock(ctx context.Context, workflow, key, workflowRunID string, now time.Time) (bool, error) {
	res, err := s.d.db.ExecContext(ctx,
		`INSERT INTO workflow_run_locks (workflow, lock_key, workflow_run_id, claimed_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (workflow, lock_key) DO UPDATE SET workflow_run_id = excluded.workflow_run_id, claimed_at = excluded.claimed_at
		 WHERE workflow_run_locks.workflow_run_id = excluded.workflow_run_id
		    OR EXISTS (SELECT 1 FROM workflow_runs r WHERE r.id = workflow_run_locks.workflow_run_id AND r.status <> ?)
		    OR (NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.id = workflow_run_locks.workflow_run_id)
		        AND workflow_run_locks.claimed_at <= excluded.claimed_at - ?)`,
		workflow, key, workflowRunID, now.UnixNano(), string(core.WorkflowRunRunning), int64(core.LockStaleAfter))
	if err != nil {
		return false, fmt.Errorf("claim lock: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim lock: %w", err)
	}
	return n > 0, nil
}

// ReleaseLock deletes the key when the workflow run holds it.
func (s *WorkflowRuns) ReleaseLock(ctx context.Context, workflow, key, workflowRunID string) error {
	return s.d.exec(ctx, "release lock",
		`DELETE FROM workflow_run_locks WHERE workflow = ? AND lock_key = ? AND workflow_run_id = ?`,
		workflow, key, workflowRunID)
}

// NodeRuns is the SQLite core.NodeRunStore.
type NodeRuns struct{ d *DB }

// Upsert stores a node run.
func (s *NodeRuns) Upsert(ctx context.Context, run core.NodeRun) error {
	data, err := encode(run)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "upsert node run",
		`INSERT INTO node_runs (workflow_run_id, node_id, number, started_at, data) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (workflow_run_id, node_id, number) DO UPDATE SET started_at = excluded.started_at, data = excluded.data`,
		run.WorkflowRunID, run.NodeID, run.Number, run.StartedAt.UTC().Format(time.RFC3339Nano), data)
}

// List returns the runs of a workflow run ordered by start, node and node run.
func (s *NodeRuns) List(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT data FROM node_runs WHERE workflow_run_id = ? ORDER BY started_at, node_id, number`, workflowRunID)
	return many[core.NodeRun](rows, err)
}

// Maps is the SQLite core.MapStore.
type Maps struct{ d *DB }

// Upsert stores a map expansion.
func (s *Maps) Upsert(ctx context.Context, exp core.MapExpansion) error {
	data, err := encode(exp)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "upsert map",
		`INSERT INTO map_expansions (workflow_run_id, node_id, data) VALUES (?, ?, ?)
		 ON CONFLICT (workflow_run_id, node_id) DO UPDATE SET data = excluded.data`, exp.WorkflowRunID, exp.NodeID, data)
}

// Get returns the expansion of a map node.
func (s *Maps) Get(ctx context.Context, workflowRunID, nodeID string) (core.MapExpansion, error) {
	return one[core.MapExpansion](s.d.db.QueryRowContext(ctx,
		`SELECT data FROM map_expansions WHERE workflow_run_id = ? AND node_id = ?`, workflowRunID, nodeID),
		fmt.Sprintf("map %s/%s", workflowRunID, nodeID))
}

// List returns the expansions of a workflow run ordered by node.
func (s *Maps) List(ctx context.Context, workflowRunID string) ([]core.MapExpansion, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM map_expansions WHERE workflow_run_id = ? ORDER BY node_id`, workflowRunID)
	return many[core.MapExpansion](rows, err)
}
