package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"orc/internal/core"
)

// Jobs is the SQLite core.JobStore.
type Jobs struct{ d *DB }

// Put stores a job, keeping an existing result.
func (s *Jobs) Put(ctx context.Context, job core.Job) error {
	if old, err := s.Get(ctx, job.ID); err == nil && old.Result != nil {
		job.Result = old.Result
	} else if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	data, err := encode(job)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put job",
		`INSERT INTO jobs (id, edge, finished, data) VALUES (?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET edge = excluded.edge, finished = excluded.finished, data = excluded.data`,
		job.ID, job.Edge, job.Result != nil, data)
}

// Get returns a job.
func (s *Jobs) Get(ctx context.Context, id string) (core.Job, error) {
	return one[core.Job](s.d.db.QueryRowContext(ctx, `SELECT data FROM jobs WHERE id = ?`, id), "job "+id)
}

// SetResult stores the first result of a job.
func (s *Jobs) SetResult(ctx context.Context, id string, res core.JobResult) (bool, error) {
	job, err := s.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if job.Result != nil {
		return false, nil
	}
	job.Result = &res
	data, err := encode(job)
	if err != nil {
		return false, err
	}
	r, err := s.d.db.ExecContext(ctx, `UPDATE jobs SET finished = 1, data = ? WHERE id = ? AND finished = 0`, data, id)
	if err != nil {
		return false, fmt.Errorf("set job result: %w", err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set job result: %w", err)
	}
	return n == 1, nil
}

// Unfinished lists jobs of an edge without a result.
func (s *Jobs) Unfinished(ctx context.Context, edge string) ([]core.Job, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM jobs WHERE edge = ? AND finished = 0 ORDER BY seq`, edge)
	return many[core.Job](rows, err)
}

// JobEvents is the SQLite core.JobEventStore.
type JobEvents struct{ d *DB }

// Append adds an event with a growing seq.
func (s *JobEvents) Append(ctx context.Context, ev core.JobEvent) error {
	var last sql.NullInt64
	if err := s.d.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM job_events WHERE job_id = ?`, ev.JobID).Scan(&last); err != nil {
		return fmt.Errorf("append job event: %w", err)
	}
	if last.Valid && last.Int64 >= ev.Seq {
		return fmt.Errorf("job %s event %d: %w", ev.JobID, ev.Seq, core.ErrAlreadyExists)
	}
	data, err := encode(ev)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "append job event", `INSERT INTO job_events (job_id, seq, data) VALUES (?, ?, ?)`, ev.JobID, ev.Seq, data)
}

// After returns events after a seq.
func (s *JobEvents) After(ctx context.Context, jobID string, after int64) ([]core.JobEvent, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM job_events WHERE job_id = ? AND seq > ? ORDER BY seq`, jobID, after)
	return many[core.JobEvent](rows, err)
}

// Affinity is the SQLite core.AffinityStore.
type Affinity struct{ d *DB }

// Get returns the edge of an (workflow run, repo) pair.
func (s *Affinity) Get(ctx context.Context, workflowRunID, repo string) (string, error) {
	var edge string
	err := s.d.db.QueryRowContext(ctx, `SELECT edge FROM affinity WHERE workflow_run_id = ? AND repo = ?`, workflowRunID, repo).Scan(&edge)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("affinity %s/%s: %w", workflowRunID, repo, core.ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("affinity: %w", err)
	}
	return edge, nil
}

// Put records the edge of an (workflow run, repo) pair.
func (s *Affinity) Put(ctx context.Context, workflowRunID, repo, edge string) error {
	return s.d.exec(ctx, "put affinity",
		`INSERT INTO affinity (workflow_run_id, repo, edge) VALUES (?, ?, ?)
		 ON CONFLICT (workflow_run_id, repo) DO UPDATE SET edge = excluded.edge`, workflowRunID, repo, edge)
}

// Edges returns the distinct edges of a workflow run, sorted.
func (s *Affinity) Edges(ctx context.Context, workflowRunID string) ([]string, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT DISTINCT edge FROM affinity WHERE workflow_run_id = ? ORDER BY edge`, workflowRunID)
	if err != nil {
		return nil, fmt.Errorf("affinity edges: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, fmt.Errorf("affinity edges: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("affinity edges: %w", err)
	}
	return out, nil
}
