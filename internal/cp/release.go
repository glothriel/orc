package cp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"orc/internal/core"
)

// ReleaseKind is the job kind that frees an instance's worktrees on an edge.
const ReleaseKind = "workspace.release"

// ReleaseDeps are the dependencies of ReleasingInstances.
type ReleaseDeps struct {
	Affinity core.AffinityStore
	Server   core.EdgeServer
	Clock    core.Clock
	Logger   *slog.Logger
}

// ReleasingInstances decorates an InstanceWriter: when an instance ends,
// it sends a workspace.release job to every edge recorded in the
// AffinityStore for that instance. The release is fire-and-forget: it is
// not stored as a job, an edge that is not connected misses it, and its
// result is dropped by the registry.
type ReleasingInstances struct {
	inner core.InstanceWriter
	d     ReleaseDeps
}

var _ core.InstanceWriter = (*ReleasingInstances)(nil)

// NewReleasingInstances returns the decorator.
func NewReleasingInstances(inner core.InstanceWriter, d ReleaseDeps) *ReleasingInstances {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &ReleasingInstances{inner: inner, d: d}
}

// Create delegates.
func (r *ReleasingInstances) Create(ctx context.Context, inst core.Instance) error {
	return r.inner.Create(ctx, inst)
}

// SaveState delegates.
func (r *ReleasingInstances) SaveState(ctx context.Context, st core.InstanceState) error {
	return r.inner.SaveState(ctx, st)
}

// Finish ends the instance, then releases its workspaces. A failed release
// is logged and does not fail Finish.
func (r *ReleasingInstances) Finish(ctx context.Context, id string, end core.InstanceEnd) error {
	if err := r.inner.Finish(ctx, id, end); err != nil {
		return err
	}
	if end.Status == core.InstanceRunning {
		return nil
	}
	if err := r.release(ctx, id); err != nil {
		r.d.Logger.Warn("workspace release", "instance", id, "error", err)
	}
	return nil
}

func (r *ReleasingInstances) release(ctx context.Context, id string) error {
	edges, err := r.d.Affinity.Edges(ctx, id)
	if err != nil {
		return fmt.Errorf("affinity edges: %w", err)
	}
	var errs []error
	for _, edge := range edges {
		job := core.Job{ID: id + "/" + ReleaseKind, InstanceID: id, Kind: ReleaseKind, Edge: edge, CreatedAt: r.d.Clock.Now()}
		err := r.d.Server.SendTo(ctx, edge, core.CPMessage{Job: &job})
		switch {
		case errors.Is(err, core.ErrNotConnected):
			r.d.Logger.Info("workspace release skipped, edge not connected", "instance", id, "edge", edge)
		case err != nil:
			errs = append(errs, fmt.Errorf("edge %s: %w", edge, err))
		default:
			r.d.Logger.Debug("workspace release sent", "instance", id, "edge", edge)
		}
	}
	return errors.Join(errs...)
}
