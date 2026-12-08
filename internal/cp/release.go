package cp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"orc/internal/core"
)

// ReleaseKind is the job kind that frees a workflow run's worktrees on an edge.
const ReleaseKind = "workspace.release"

// ReleaseDeps are the dependencies of ReleasingWorkflowRuns.
type ReleaseDeps struct {
	Affinity core.AffinityStore
	// Reader loads the finishing workflow run for its sandbox owner; nil
	// leaves SandboxRunID empty.
	Reader core.WorkflowRunReader
	Server core.EdgeServer
	Clock  core.Clock
	Logger *slog.Logger
}

// ReleasingWorkflowRuns decorates an WorkflowRunWriter: when a workflow run ends,
// it sends a workspace.release job to every edge recorded in the
// AffinityStore for that workflow run. The release is fire-and-forget: it is
// not stored as a job, an edge that is not connected misses it, and its
// result is dropped by the registry.
type ReleasingWorkflowRuns struct {
	inner core.WorkflowRunWriter
	d     ReleaseDeps
}

var _ core.WorkflowRunWriter = (*ReleasingWorkflowRuns)(nil)

// NewReleasingWorkflowRuns returns the decorator.
func NewReleasingWorkflowRuns(inner core.WorkflowRunWriter, d ReleaseDeps) *ReleasingWorkflowRuns {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &ReleasingWorkflowRuns{inner: inner, d: d}
}

// Create delegates.
func (r *ReleasingWorkflowRuns) Create(ctx context.Context, inst core.WorkflowRun) error {
	return r.inner.Create(ctx, inst)
}

// SaveState delegates.
func (r *ReleasingWorkflowRuns) SaveState(ctx context.Context, st core.WorkflowRunState) error {
	return r.inner.SaveState(ctx, st)
}

// Finish ends the workflow run, then releases its workspaces. A failed release
// is logged and does not fail Finish.
func (r *ReleasingWorkflowRuns) Finish(ctx context.Context, id string, end core.WorkflowRunEnd) error {
	if err := r.inner.Finish(ctx, id, end); err != nil {
		return err
	}
	if end.Status == core.WorkflowRunRunning {
		return nil
	}
	if err := r.release(ctx, id); err != nil {
		r.d.Logger.Warn("workspace release", "workflow_run", id, "error", err)
	}
	return nil
}

func (r *ReleasingWorkflowRuns) release(ctx context.Context, id string) error {
	var owner string
	if r.d.Reader != nil {
		run, err := r.d.Reader.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("load workflow run: %w", err)
		}
		owner = run.SandboxRunID
	}
	edges, err := r.d.Affinity.Edges(ctx, id)
	if err != nil {
		return fmt.Errorf("affinity edges: %w", err)
	}
	var errs []error
	for _, edge := range edges {
		job := core.Job{ID: id + "/" + ReleaseKind, WorkflowRunID: id, SandboxRunID: owner, Kind: ReleaseKind, Edge: edge, CreatedAt: r.d.Clock.Now()}
		err := r.d.Server.SendTo(ctx, edge, core.CPMessage{Job: &job})
		switch {
		case errors.Is(err, core.ErrNotConnected):
			r.d.Logger.Info("workspace release skipped, edge not connected", "workflow_run", id, "edge", edge)
		case err != nil:
			errs = append(errs, fmt.Errorf("edge %s: %w", edge, err))
		default:
			r.d.Logger.Debug("workspace release sent", "workflow_run", id, "edge", edge)
		}
	}
	return errors.Join(errs...)
}
