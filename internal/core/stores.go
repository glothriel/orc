package core

import (
	"context"
	"time"
)

// WorkflowStore keeps immutable workflows by hash.
type WorkflowStore interface {
	Put(ctx context.Context, def Workflow) error
	// Get returns ErrNotFound for an unknown hash.
	Get(ctx context.Context, hash string) (Workflow, error)
	// Latest returns the most recently stored workflow with this name.
	Latest(ctx context.Context, name string) (Workflow, error)
}

// WorkflowRunWriter writes workflow runs and their state (engine).
type WorkflowRunWriter interface {
	// Create is idempotent by ID.
	Create(ctx context.Context, inst WorkflowRun) error
	SaveState(ctx context.Context, st WorkflowRunState) error
	Finish(ctx context.Context, id string, end WorkflowRunEnd) error
}

// WorkflowRunArchiveWriter sets the archived flag of workflow runs.
type WorkflowRunArchiveWriter interface {
	// SetArchived sets the flag on all ids in one transaction, keeping
	// UpdatedAt. An unknown ID returns ErrNotFound and changes nothing.
	SetArchived(ctx context.Context, ids []string, archived bool) error
}

// WorkflowRunReader reads workflow runs and their state.
type WorkflowRunReader interface {
	Get(ctx context.Context, id string) (WorkflowRun, error)
	State(ctx context.Context, id string) (WorkflowRunState, error)
	List(ctx context.Context, f WorkflowRunFilter) ([]WorkflowRun, error)
	// Active returns running workflow runs of a workflow for a subject.
	Active(ctx context.Context, workflow, subject string) ([]WorkflowRun, error)
}

// LockStaleAfter is how long a claim of a lock key whose holder has no workflow
// run row is held: the start is in flight until then.
const LockStaleAfter = 5 * time.Minute

// WorkflowRunLocker claims the lock keys of triggers atomically.
type WorkflowRunLocker interface {
	// ClaimLock gives the key of a workflow to a workflow run and reports
	// whether it got it. It does when the key is free, when the holder is the
	// same workflow run (a redelivered event), when the holder ended (any status
	// other than running), or when the holder has no workflow run row and the
	// claim is older than LockStaleAfter.
	ClaimLock(ctx context.Context, workflow, key, workflowRunID string, now time.Time) (bool, error)
	// ReleaseLock frees the key when the workflow run holds it; otherwise it does nothing.
	ReleaseLock(ctx context.Context, workflow, key, workflowRunID string) error
}

// NodeRunStore keeps node run projections (upsert by workflow run+node+node run).
type NodeRunStore interface {
	Upsert(ctx context.Context, run NodeRun) error
	List(ctx context.Context, workflowRunID string) ([]NodeRun, error)
}

// MapStore keeps map expansions (upsert by workflow run+node).
type MapStore interface {
	Upsert(ctx context.Context, exp MapExpansion) error
	// Get returns ErrNotFound when the node was never expanded.
	Get(ctx context.Context, workflowRunID, nodeID string) (MapExpansion, error)
	List(ctx context.Context, workflowRunID string) ([]MapExpansion, error)
}

// JobStore keeps jobs (CP).
type JobStore interface {
	// Put stores a job; an existing result is kept.
	Put(ctx context.Context, job Job) error
	// Get returns ErrNotFound for an unknown job.
	Get(ctx context.Context, id string) (Job, error)
	// SetResult is idempotent: the first result wins and true is returned
	// only when it was stored now.
	SetResult(ctx context.Context, id string, res JobResult) (bool, error)
	// Unfinished lists jobs of a worker without a result, in creation order;
	// worker "" lists jobs not assigned to any worker.
	Unfinished(ctx context.Context, worker string) ([]Job, error)
}

// JobEventStore keeps job progress events.
type JobEventStore interface {
	// Append rejects (ErrAlreadyExists) seq lower or equal to the last stored one.
	Append(ctx context.Context, ev JobEvent) error
	// After returns events with seq > after, in order.
	After(ctx context.Context, jobID string, after int64) ([]JobEvent, error)
}

// AffinityStore remembers which worker serves an (workflow run, repo) pair.
type AffinityStore interface {
	// Get returns ErrNotFound when no worker was chosen yet.
	Get(ctx context.Context, workflowRunID, repo string) (string, error)
	Put(ctx context.Context, workflowRunID, repo, worker string) error
	// Workers returns the distinct workers of a workflow run, sorted.
	Workers(ctx context.Context, workflowRunID string) ([]string, error)
}

// SnapshotStore keeps the last known state of external entities.
type SnapshotStore interface {
	Get(ctx context.Context, ref EntityRef) (*EntitySnapshot, error)
	Put(ctx context.Context, snap EntitySnapshot) error
}

// Inbox keeps domain events deduplicated by DedupeKey.
type Inbox interface {
	// Add reports whether the event was new.
	Add(ctx context.Context, ev Event) (bool, error)
	MarkRouted(ctx context.Context, dedupeKey string) error
	Unrouted(ctx context.Context) ([]Event, error)
	Since(ctx context.Context, t time.Time) ([]Event, error)
}

// SubscriptionStore keeps event subscriptions of waiting workflow runs.
type SubscriptionStore interface {
	Add(ctx context.Context, sub Subscription) error
	Remove(ctx context.Context, id string) error
	Matching(ctx context.Context, ev Event) ([]Subscription, error)
	// ForWorkflowRun returns the workflow run's stored subscriptions, by ID.
	ForWorkflowRun(ctx context.Context, workflowRunID string) ([]Subscription, error)
}

// SubscriptionLister lists all stored subscriptions; the stores of
// SubscriptionStore implement it too.
type SubscriptionLister interface {
	// All returns every stored subscription, by ID.
	All(ctx context.Context) ([]Subscription, error)
}

// CursorStore keeps poller cursors.
type CursorStore interface {
	Get(ctx context.Context, name string) (PollCursor, error)
	Put(ctx context.Context, c PollCursor) error
}
