package events

import (
	"context"
	"fmt"
	"log/slog"

	"orc/internal/core"
)

// ReconcileDeps are the dependencies of reconcile.
type ReconcileDeps struct {
	// Sources and Differs are looked up by EntityRef.Source.
	Sources   core.Lookup[core.Source]
	Differs   core.Lookup[core.Differ]
	Snapshots core.SnapshotStore
	Inbox     core.Inbox
	Router    Router
	Logger    *slog.Logger
}

// Reconcile computes domain events of an entity from the difference of
// its snapshots and routes the new ones.
type Reconcile struct {
	d ReconcileDeps
}

// NewReconcile returns reconcile.
func NewReconcile(d ReconcileDeps) *Reconcile {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Reconcile{d: d}
}

// Reconcile fetches the entity, diffs it against the stored snapshot,
// adds the events to the inbox (duplicates are skipped), stores the
// snapshot and routes the added events.
func (r *Reconcile) Reconcile(ctx context.Context, ref core.EntityRef) error {
	src, ok := r.d.Sources.Get(ref.Source)
	if !ok {
		return fmt.Errorf("reconcile %s: unknown source: %w", ref.Source, core.ErrNotFound)
	}
	differ, ok := r.d.Differs.Get(ref.Source)
	if !ok {
		return fmt.Errorf("reconcile %s: no differ: %w", ref.Source, core.ErrNotFound)
	}
	cur, err := src.Fetch(ctx, ref)
	if err != nil {
		return fmt.Errorf("reconcile %s %s: fetch: %w", ref.Source, ref.ID, err)
	}
	cur.Ref = ref
	prev, err := r.d.Snapshots.Get(ctx, ref)
	if err != nil {
		return fmt.Errorf("reconcile %s: %w", ref.ID, err)
	}
	evs, err := differ.Diff(prev, cur)
	if err != nil {
		return fmt.Errorf("reconcile %s: diff: %w", ref.ID, err)
	}
	var added []core.Event
	for _, ev := range evs {
		isNew, err := r.d.Inbox.Add(ctx, ev)
		if err != nil {
			return fmt.Errorf("reconcile %s: %w", ref.ID, err)
		}
		if isNew {
			added = append(added, ev)
		}
	}
	if err := r.d.Snapshots.Put(ctx, cur); err != nil {
		return fmt.Errorf("reconcile %s: %w", ref.ID, err)
	}
	return r.route(ctx, added)
}

// Publish adds an event raised inside orc (not observed on an entity,
// e.g. feedback from a side chat) to the inbox and routes it when it is new.
func (r *Reconcile) Publish(ctx context.Context, ev core.Event) error {
	isNew, err := r.d.Inbox.Add(ctx, ev)
	if err != nil {
		return fmt.Errorf("publish %s: %w", ev.DedupeKey, err)
	}
	if !isNew {
		return nil
	}
	return r.route(ctx, []core.Event{ev})
}

// RouteUnrouted routes the events added to the inbox but never marked
// routed (a crash between Add and Route); called at CP start.
func (r *Reconcile) RouteUnrouted(ctx context.Context) error {
	evs, err := r.d.Inbox.Unrouted(ctx)
	if err != nil {
		return fmt.Errorf("unrouted events: %w", err)
	}
	return r.route(ctx, evs)
}

func (r *Reconcile) route(ctx context.Context, evs []core.Event) error {
	for _, ev := range evs {
		if err := r.d.Router.Route(ctx, ev); err != nil {
			return fmt.Errorf("route %s: %w", ev.DedupeKey, err)
		}
		if err := r.d.Inbox.MarkRouted(ctx, ev.DedupeKey); err != nil {
			return fmt.Errorf("route %s: %w", ev.DedupeKey, err)
		}
		r.d.Logger.Info("event", "type", ev.Type, "subject", ev.Subject, "actor", ev.Actor.Login, "key", ev.DedupeKey)
	}
	return nil
}
