//go:build integration

package dbos_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// gate records the children that run and blocks each until released.
type gate struct {
	mu      sync.Mutex
	started []string
	peak    map[string]int
	live    map[string]int
	release chan struct{}
	seen    chan string
}

func newGate() *gate {
	return &gate{peak: map[string]int{}, live: map[string]int{}, release: make(chan struct{}, 100), seen: make(chan string, 100)}
}

func (g *gate) child(ctx context.Context, in core.RunInput) error {
	part := in.Concurrency.Partition
	g.mu.Lock()
	g.started = append(g.started, in.WorkflowRunID)
	g.live[part]++
	g.peak[part] = max(g.peak[part], g.live[part])
	g.mu.Unlock()
	g.seen <- in.WorkflowRunID
	defer func() {
		g.mu.Lock()
		g.live[part]--
		g.mu.Unlock()
	}()
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func startChildren(ctx context.Context, d core.Durable, parent string, partition string, n, limit int) error {
	for i := 1; i <= n; i++ {
		in := core.RunInput{
			WorkflowRunID: parent + "/" + partition + "/" + string(rune('0'+i)), ParentID: parent,
			Concurrency: &core.Concurrency{Max: limit, OnLimit: core.ConcurrencyQueue, Partition: parent + "/" + partition},
		}
		if err := d.StartChild(ctx, in); err != nil {
			return err
		}
	}
	return nil
}

func TestQueueLimitsPerPartition(t *testing.T) {
	ctx := context.Background()
	g := newGate()
	h := newHost(t, t.TempDir(), func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if in.ParentID != "" {
			return g.child(ctx, in)
		}
		if err := startChildren(ctx, d, in.WorkflowRunID, "a", 5, 2); err != nil {
			return err
		}
		// the same max on another node and another workflow run is counted apart
		return startChildren(ctx, d, in.WorkflowRunID, "b", 2, 2)
	})
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "p"}))
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "q"}))
	require.NoError(t, h.Wait(ctx, "p"))
	require.NoError(t, h.Wait(ctx, "q"))

	// two of "a" and two of "b" run at once in each of p and q: 8 in all
	for range 8 {
		select {
		case <-g.seen:
		case <-time.After(20 * time.Second):
			t.Fatal("children of other partitions are held back")
		}
	}
	select {
	case id := <-g.seen:
		t.Fatalf("%s started above the limit", id)
	case <-time.After(500 * time.Millisecond):
	}
	for range 100 {
		g.release <- struct{}{}
	}
	for range 2 * 3 {
		select {
		case <-g.seen:
		case <-time.After(20 * time.Second):
			t.Fatal("waiting children did not start")
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for part, peak := range g.peak {
		require.LessOrEqual(t, peak, 2, part)
	}
	// FIFO: the first two children queued are the two that ran first
	for _, run := range []string{"p", "q"} {
		var got []string
		for _, id := range g.started {
			if strings.HasPrefix(id, run+"/a/") {
				got = append(got, id)
			}
		}
		require.Len(t, got, 5)
		require.ElementsMatch(t, []string{run + "/a/1", run + "/a/2"}, got[:2])
	}
}

func TestQueueDuplicateStartIsNoop(t *testing.T) {
	ctx := context.Background()
	var runs atomic.Int32
	h := newHost(t, t.TempDir(), func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if in.ParentID != "" {
			runs.Add(1)
			return nil
		}
		c := core.RunInput{WorkflowRunID: "p/c", ParentID: "p", Concurrency: &core.Concurrency{Max: 1, Partition: "p/n"}}
		if err := d.StartChild(ctx, c); err != nil {
			return err
		}
		return d.StartChild(ctx, c)
	})
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "p"}))
	require.NoError(t, h.Wait(ctx, "p"))
	require.NoError(t, h.Wait(ctx, "p/c"))
	time.Sleep(300 * time.Millisecond)
	require.EqualValues(t, 1, runs.Load())
}

// TestQueuedChildrenSurviveRestart: with max 1, the first child blocks, the
// host is closed with the others waiting, and the next host starts them all.
func TestQueuedChildrenSurviveRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	firstSeen := make(chan struct{})
	var once sync.Once
	first := newHost(t, dir, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if in.ParentID != "" {
			once.Do(func() { close(firstSeen) })
			<-ctx.Done()
			return ctx.Err()
		}
		return startChildren(ctx, d, in.WorkflowRunID, "n", 3, 1)
	})
	require.NoError(t, first.Start(ctx, core.RunInput{WorkflowRunID: "p"}))
	require.NoError(t, first.Wait(ctx, "p"))
	<-firstSeen
	require.NoError(t, first.Close(ctx))

	var mu sync.Mutex
	var ran []string
	var live, peak int
	second := newHost(t, dir, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if in.ParentID == "" {
			return nil
		}
		mu.Lock()
		live++
		peak = max(peak, live)
		ran = append(ran, in.WorkflowRunID)
		mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		live--
		mu.Unlock()
		return nil
	})
	for _, id := range []string{"p/n/1", "p/n/2", "p/n/3"} {
		require.NoError(t, second.Wait(ctx, id))
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, ran, 3)
	require.Equal(t, 1, peak)
}
