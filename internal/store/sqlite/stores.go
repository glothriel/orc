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

// Definitions returns the core.DefinitionStore.
func (d *DB) Definitions() *Definitions { return &Definitions{d: d} }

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

// Definitions is the SQLite core.DefinitionStore.
type Definitions struct{ d *DB }

// Put stores a definition; the latest put of a name wins.
func (s *Definitions) Put(ctx context.Context, def core.Definition) error {
	data, err := encode(def)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put definition",
		`INSERT INTO definitions (hash, name, data) VALUES (?, ?, ?)
		 ON CONFLICT (hash) DO UPDATE SET seq = (SELECT MAX(seq) + 1 FROM definitions), data = excluded.data`,
		def.Hash, def.Name, data)
}

// Get returns a definition by hash.
func (s *Definitions) Get(ctx context.Context, hash string) (core.Definition, error) {
	return one[core.Definition](s.d.db.QueryRowContext(ctx, `SELECT data FROM definitions WHERE hash = ?`, hash), "definition "+hash)
}

// Latest returns the most recently stored definition with a name.
func (s *Definitions) Latest(ctx context.Context, name string) (core.Definition, error) {
	return one[core.Definition](s.d.db.QueryRowContext(ctx,
		`SELECT data FROM definitions WHERE name = ? ORDER BY seq DESC LIMIT 1`, name), "definition "+name)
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
		`INSERT INTO workflow_runs (id, definition, parent_id, subject, status, data) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (id) DO NOTHING`,
		inst.ID, inst.DefinitionName, inst.ParentID, inst.Subject, string(inst.Status), data)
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
	if f.Definition != "" {
		q += ` AND definition = ?`
		args = append(args, f.Definition)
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

// Active returns running workflow runs of a definition for a subject.
func (s *WorkflowRuns) Active(ctx context.Context, definition, subject string) ([]core.WorkflowRun, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT data FROM workflow_runs WHERE definition = ? AND subject = ? AND status = ? ORDER BY id`,
		definition, subject, string(core.WorkflowRunRunning))
	return many[core.WorkflowRun](rows, err)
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
		`INSERT INTO node_runs (workflow_run_id, node_id, visit, started_at, data) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (workflow_run_id, node_id, visit) DO UPDATE SET started_at = excluded.started_at, data = excluded.data`,
		run.WorkflowRunID, run.NodeID, run.Visit, run.StartedAt.UTC().Format(time.RFC3339Nano), data)
}

// List returns the runs of a workflow run ordered by start, node and visit.
func (s *NodeRuns) List(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT data FROM node_runs WHERE workflow_run_id = ? ORDER BY started_at, node_id, visit`, workflowRunID)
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
