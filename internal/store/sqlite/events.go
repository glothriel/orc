package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"orc/internal/core"
)

// sortableTime is a fixed-width UTC time format that sorts as text.
const sortableTime = "2006-01-02T15:04:05.000000000Z"

func timeKey(t time.Time) string { return t.UTC().Format(sortableTime) }

// Snapshots returns the core.SnapshotStore.
func (d *DB) Snapshots() *Snapshots { return &Snapshots{d: d} }

// Inbox returns the core.Inbox.
func (d *DB) Inbox() *Inbox { return &Inbox{d: d} }

// Subscriptions returns the core.SubscriptionStore.
func (d *DB) Subscriptions() *Subscriptions { return &Subscriptions{d: d} }

// Cursors returns the core.CursorStore.
func (d *DB) Cursors() *Cursors { return &Cursors{d: d} }

// Snapshots is the SQLite core.SnapshotStore.
type Snapshots struct{ d *DB }

// Get returns the snapshot of an entity, or nil when none was stored.
func (s *Snapshots) Get(ctx context.Context, ref core.EntityRef) (*core.EntitySnapshot, error) {
	snap, err := one[core.EntitySnapshot](s.d.db.QueryRowContext(ctx,
		`SELECT data FROM snapshots WHERE source = ? AND kind = ? AND id = ?`, ref.Source, ref.Kind, ref.ID), "snapshot")
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &snap, nil
}

// Put replaces the snapshot of an entity.
func (s *Snapshots) Put(ctx context.Context, snap core.EntitySnapshot) error {
	data, err := encode(snap)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put snapshot",
		`INSERT INTO snapshots (source, kind, id, data) VALUES (?, ?, ?, ?)
		 ON CONFLICT (source, kind, id) DO UPDATE SET data = excluded.data`, snap.Ref.Source, snap.Ref.Kind, snap.Ref.ID, data)
}

// Inbox is the SQLite core.Inbox.
type Inbox struct{ d *DB }

// Add stores an event unless its DedupeKey is known.
func (s *Inbox) Add(ctx context.Context, ev core.Event) (bool, error) {
	data, err := encode(ev)
	if err != nil {
		return false, err
	}
	r, err := s.d.db.ExecContext(ctx,
		`INSERT INTO inbox (dedupe_key, at, data) VALUES (?, ?, ?) ON CONFLICT (dedupe_key) DO NOTHING`,
		ev.DedupeKey, timeKey(ev.At), data)
	if err != nil {
		return false, fmt.Errorf("inbox add: %w", err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("inbox add: %w", err)
	}
	return n == 1, nil
}

// MarkRouted marks an event as routed; unknown keys are ignored.
func (s *Inbox) MarkRouted(ctx context.Context, dedupeKey string) error {
	return s.d.exec(ctx, "inbox mark routed", `UPDATE inbox SET routed = 1 WHERE dedupe_key = ?`, dedupeKey)
}

// Unrouted returns events not marked routed, in insertion order.
func (s *Inbox) Unrouted(ctx context.Context) ([]core.Event, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM inbox WHERE routed = 0 ORDER BY seq`)
	return many[core.Event](rows, err)
}

// Since returns events with At >= t, ordered by At then insertion.
func (s *Inbox) Since(ctx context.Context, t time.Time) ([]core.Event, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM inbox WHERE at >= ? ORDER BY at, seq`, timeKey(t))
	return many[core.Event](rows, err)
}

// Subscriptions is the SQLite core.SubscriptionStore.
type Subscriptions struct{ d *DB }

// Add stores (or replaces) a subscription.
func (s *Subscriptions) Add(ctx context.Context, sub core.Subscription) error {
	data, err := encode(sub)
	if err != nil {
		return err
	}
	return s.tx(ctx, "add subscription", func(tx *sql.Tx) error {
		if err := txExec(ctx, tx, `DELETE FROM subscription_types WHERE subscription_id = ?`, sub.ID); err != nil {
			return err
		}
		if err := txExec(ctx, tx,
			`INSERT INTO subscriptions (id, workflow_run_id, data) VALUES (?, ?, ?)
			 ON CONFLICT (id) DO UPDATE SET workflow_run_id = excluded.workflow_run_id, data = excluded.data`,
			sub.ID, sub.WorkflowRunID, data); err != nil {
			return err
		}
		for _, typ := range sub.Types() {
			if err := txExec(ctx, tx,
				`INSERT INTO subscription_types (subscription_id, type) VALUES (?, ?) ON CONFLICT DO NOTHING`, sub.ID, typ); err != nil {
				return err
			}
		}
		return nil
	})
}

// Remove deletes a subscription; unknown IDs are ignored.
func (s *Subscriptions) Remove(ctx context.Context, id string) error {
	return s.tx(ctx, "remove subscription", func(tx *sql.Tx) error {
		if err := txExec(ctx, tx, `DELETE FROM subscription_types WHERE subscription_id = ?`, id); err != nil {
			return err
		}
		return txExec(ctx, tx, `DELETE FROM subscriptions WHERE id = ?`, id)
	})
}

// Matching returns the subscriptions listening to the event type, by ID.
func (s *Subscriptions) Matching(ctx context.Context, ev core.Event) ([]core.Subscription, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT s.data FROM subscriptions s JOIN subscription_types t ON t.subscription_id = s.id
		 WHERE t.type = ? ORDER BY s.id`, ev.Type)
	return many[core.Subscription](rows, err)
}

// ForWorkflowRun returns the workflow run's subscriptions, by ID.
func (s *Subscriptions) ForWorkflowRun(ctx context.Context, workflowRunID string) ([]core.Subscription, error) {
	rows, err := s.d.db.QueryContext(ctx,
		`SELECT data FROM subscriptions WHERE workflow_run_id = ? ORDER BY id`, workflowRunID)
	return many[core.Subscription](rows, err)
}

// All returns every subscription, by ID.
func (s *Subscriptions) All(ctx context.Context) ([]core.Subscription, error) {
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM subscriptions ORDER BY id`)
	return many[core.Subscription](rows, err)
}

func (s *Subscriptions) tx(ctx context.Context, what string, fn func(tx *sql.Tx) error) error {
	tx, err := s.d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func txExec(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	return nil
}

// Cursors is the SQLite core.CursorStore.
type Cursors struct{ d *DB }

// Get returns a cursor; ErrNotFound when it was never stored.
func (s *Cursors) Get(ctx context.Context, name string) (core.PollCursor, error) {
	return one[core.PollCursor](s.d.db.QueryRowContext(ctx, `SELECT data FROM cursors WHERE name = ?`, name), "cursor "+name)
}

// Put stores a cursor.
func (s *Cursors) Put(ctx context.Context, c core.PollCursor) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put cursor",
		`INSERT INTO cursors (name, data) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET data = excluded.data`, c.Name, data)
}
