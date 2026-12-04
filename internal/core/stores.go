package core

import (
	"context"
	"time"
)

// DefinitionStore keeps immutable definitions by hash.
type DefinitionStore interface {
	Put(ctx context.Context, def Definition) error
	// Get returns ErrNotFound for an unknown hash.
	Get(ctx context.Context, hash string) (Definition, error)
	// Latest returns the most recently stored definition with this name.
	Latest(ctx context.Context, name string) (Definition, error)
}

// InstanceWriter writes instances and their state (engine).
type InstanceWriter interface {
	// Create is idempotent by ID.
	Create(ctx context.Context, inst Instance) error
	SaveState(ctx context.Context, st InstanceState) error
	Finish(ctx context.Context, id string, end InstanceEnd) error
}

// InstanceArchiveWriter sets the archived flag of instances.
type InstanceArchiveWriter interface {
	// SetArchived sets the flag on all ids in one transaction, keeping
	// UpdatedAt. An unknown ID returns ErrNotFound and changes nothing.
	SetArchived(ctx context.Context, ids []string, archived bool) error
}

// InstanceReader reads instances and their state.
type InstanceReader interface {
	Get(ctx context.Context, id string) (Instance, error)
	State(ctx context.Context, id string) (InstanceState, error)
	List(ctx context.Context, f InstanceFilter) ([]Instance, error)
	// Active returns running instances of a definition for a subject.
	Active(ctx context.Context, definition, subject string) ([]Instance, error)
}

// NodeRunStore keeps node run projections (upsert by instance+node+visit).
type NodeRunStore interface {
	Upsert(ctx context.Context, run NodeRun) error
	List(ctx context.Context, instanceID string) ([]NodeRun, error)
}

// MapStore keeps map expansions (upsert by instance+node).
type MapStore interface {
	Upsert(ctx context.Context, exp MapExpansion) error
	// Get returns ErrNotFound when the node was never expanded.
	Get(ctx context.Context, instanceID, nodeID string) (MapExpansion, error)
	List(ctx context.Context, instanceID string) ([]MapExpansion, error)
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
	// Unfinished lists jobs of an edge without a result, in creation order;
	// edge "" lists jobs not assigned to any edge.
	Unfinished(ctx context.Context, edge string) ([]Job, error)
}

// JobEventStore keeps job progress events.
type JobEventStore interface {
	// Append rejects (ErrAlreadyExists) seq lower or equal to the last stored one.
	Append(ctx context.Context, ev JobEvent) error
	// After returns events with seq > after, in order.
	After(ctx context.Context, jobID string, after int64) ([]JobEvent, error)
}

// AffinityStore remembers which edge serves an (instance, repo) pair.
type AffinityStore interface {
	// Get returns ErrNotFound when no edge was chosen yet.
	Get(ctx context.Context, instanceID, repo string) (string, error)
	Put(ctx context.Context, instanceID, repo, edge string) error
	// Edges returns the distinct edges of an instance, sorted.
	Edges(ctx context.Context, instanceID string) ([]string, error)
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

// SubscriptionStore keeps event subscriptions of waiting instances.
type SubscriptionStore interface {
	Add(ctx context.Context, sub Subscription) error
	Remove(ctx context.Context, id string) error
	Matching(ctx context.Context, ev Event) ([]Subscription, error)
	// ForInstance returns the instance's stored subscriptions, by ID.
	ForInstance(ctx context.Context, instanceID string) ([]Subscription, error)
}

// CursorStore keeps poller cursors.
type CursorStore interface {
	Get(ctx context.Context, name string) (PollCursor, error)
	Put(ctx context.Context, c PollCursor) error
}
