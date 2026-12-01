package events_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
)

// blockingReconciler blocks every reconcile until released and records
// the maximum concurrency per entity and overall.
type blockingReconciler struct {
	mu        sync.Mutex
	started   chan core.EntityRef
	release   chan struct{}
	active    map[core.EntityRef]int
	maxPerRef int
	count     map[core.EntityRef]int
}

func newBlocking() *blockingReconciler {
	return &blockingReconciler{started: make(chan core.EntityRef, 100), release: make(chan struct{}),
		active: map[core.EntityRef]int{}, count: map[core.EntityRef]int{}}
}

func (b *blockingReconciler) Reconcile(ctx context.Context, r core.EntityRef) error {
	b.mu.Lock()
	b.active[r]++
	b.count[r]++
	b.maxPerRef = max(b.maxPerRef, b.active[r])
	b.mu.Unlock()
	b.started <- r
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	b.mu.Lock()
	b.active[r]--
	b.mu.Unlock()
	return errors.New("logged and dropped")
}

func TestQueueCoalescesAndLocksPerEntity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rec := newBlocking()
	q := events.NewQueue(rec, 0, nil)
	q.Enqueue(ref("a"))
	q.Enqueue(ref("a"))
	q.Enqueue(ref("b"))
	require.Equal(t, 2, q.Len(), "the same entity is queued once")

	done := make(chan struct{})
	go func() { _ = q.Run(ctx); close(done) }()
	got := map[string]bool{(<-rec.started).ID: true, (<-rec.started).ID: true}
	require.Equal(t, map[string]bool{"a": true, "b": true}, got)

	// a is running: enqueueing it twice queues one more run after it ends
	q.Enqueue(ref("a"))
	q.Enqueue(ref("a"))
	require.Equal(t, 0, q.Len())
	rec.release <- struct{}{}
	rec.release <- struct{}{}
	require.Equal(t, "a", (<-rec.started).ID)
	rec.release <- struct{}{}
	<-q.Idle()
	cancel()
	<-done
	require.Equal(t, 1, rec.maxPerRef)
	require.Equal(t, 2, rec.count[ref("a")])
	require.Equal(t, 1, rec.count[ref("b")])
}

func TestQueueRunsFourWorkers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := newBlocking()
	q := events.NewQueue(rec, events.DefaultWorkers, nil)
	for _, id := range []string{"1", "2", "3", "4", "5"} {
		q.Enqueue(ref(id))
	}
	go func() { _ = q.Run(ctx) }()
	for range 4 {
		<-rec.started
	}
	require.Equal(t, 1, q.Len(), "four entities run in parallel, the fifth waits")
	for range 5 {
		rec.release <- struct{}{}
	}
	<-q.Idle()
}
