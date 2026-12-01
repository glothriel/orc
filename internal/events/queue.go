package events

import (
	"context"
	"log/slog"
	"sync"

	"orc/internal/core"
)

// DefaultWorkers is the number of reconcile workers.
const DefaultWorkers = 4

// Queue is the in-memory reconcile queue. An entity is queued at most
// once (coalescing) and reconciled by at most one worker at a time
// (per-entity lock): an entity enqueued while it is being reconciled is
// queued again when that reconcile ends.
type Queue struct {
	rec     Reconciler
	workers int
	logger  *slog.Logger

	mu      sync.Mutex
	pending []core.EntityRef
	queued  map[core.EntityRef]bool
	running map[core.EntityRef]bool
	again   map[core.EntityRef]bool
	wake    chan struct{}
	idle    chan struct{}
}

// NewQueue returns a queue served by workers workers (DefaultWorkers when
// workers < 1).
func NewQueue(rec Reconciler, workers int, logger *slog.Logger) *Queue {
	if workers < 1 {
		workers = DefaultWorkers
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Queue{rec: rec, workers: workers, logger: logger,
		queued: map[core.EntityRef]bool{}, running: map[core.EntityRef]bool{}, again: map[core.EntityRef]bool{},
		wake: make(chan struct{}, 1)}
}

// Enqueue queues an entity unless it is already queued.
func (q *Queue) Enqueue(ref core.EntityRef) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.running[ref]:
		q.again[ref] = true
	case q.queued[ref]:
	default:
		q.pushLocked(ref)
	}
}

func (q *Queue) pushLocked(ref core.EntityRef) {
	q.pending = append(q.pending, ref)
	q.queued[ref] = true
	q.signal()
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Len returns the number of queued (not running) entities.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending)
}

// Idle returns a channel closed when nothing is queued or running.
func (q *Queue) Idle() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.idleLocked() {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if q.idle == nil {
		q.idle = make(chan struct{})
	}
	return q.idle
}

func (q *Queue) idleLocked() bool { return len(q.pending) == 0 && len(q.running) == 0 }

// Run serves the queue until ctx is done.
func (q *Queue) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for range q.workers {
		wg.Add(1)
		go func() { defer wg.Done(); q.work(ctx) }()
	}
	wg.Wait()
	return nil
}

func (q *Queue) work(ctx context.Context) {
	for ctx.Err() == nil {
		ref, ok := q.take()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-q.wake:
				continue
			}
		}
		if err := q.rec.Reconcile(ctx, ref); err != nil {
			q.logger.Warn("reconcile failed", "source", ref.Source, "kind", ref.Kind, "id", ref.ID, "err", err)
		}
		q.done(ref)
	}
}

func (q *Queue) take() (core.EntityRef, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return core.EntityRef{}, false
	}
	ref := q.pending[0]
	q.pending = q.pending[1:]
	delete(q.queued, ref)
	q.running[ref] = true
	if len(q.pending) > 0 {
		q.signal()
	}
	return ref, true
}

func (q *Queue) done(ref core.EntityRef) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.running, ref)
	if q.again[ref] {
		delete(q.again, ref)
		q.pushLocked(ref)
	}
	if q.idle != nil && q.idleLocked() {
		close(q.idle)
		q.idle = nil
	}
}
