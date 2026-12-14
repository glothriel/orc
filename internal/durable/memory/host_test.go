package memory_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/durable/memory"
	"orc/internal/sys"
	sysmem "orc/internal/sys/memory"
)

func TestContract(t *testing.T) {
	contracttest.RunDurable(t, func(t *testing.T, wf core.WorkflowFunc) core.WorkflowHost {
		h := memory.NewHost(sys.NewClock(), wf)
		t.Cleanup(func() { _ = h.Close(context.Background()) })
		return h
	})
}

func newClock() *sysmem.Clock {
	return sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}

func wait(t *testing.T, h *memory.Host, id string) {
	t.Helper()
	done, err := h.Done(id)
	require.NoError(t, err)
	<-done
}

// counterWorkflow runs three steps, a recv and a send; it records live
// executions of each step in calls.
func counterWorkflow(calls map[string]int, results chan<- int) core.WorkflowFunc {
	return func(ctx context.Context, d core.Durable, in core.RunInput) error {
		sum := 0
		for i := range 3 {
			var n int
			name := fmt.Sprintf("s%d", i)
			if err := d.Step(ctx, name, func(context.Context) (any, error) {
				calls[name]++
				return i + 1, nil
			}, &n); err != nil {
				return err
			}
			sum += n
		}
		var extra int
		if _, err := d.Recv(ctx, "in", 0, &extra); err != nil {
			return err
		}
		if err := d.Send(ctx, "sink", "out", sum+extra); err != nil {
			return err
		}
		results <- sum + extra
		return nil
	}
}

func TestCrashAndReplay(t *testing.T) {
	ctx := context.Background()
	for idx := range 5 {
		t.Run(fmt.Sprintf("crash after entry %d", idx), func(t *testing.T) {
			calls := map[string]int{}
			results := make(chan int, 2)
			h := memory.NewHost(newClock(), counterWorkflow(calls, results))
			h.CrashAfter("w", idx)
			require.NoError(t, h.Send(ctx, "w", "in", 10))
			require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
			<-h.Crashed()
			require.NoError(t, h.Launch(ctx))
			wait(t, h, "w")
			require.Equal(t, 16, <-results)
			for _, n := range calls {
				require.Equal(t, 1, n, "each step runs live once")
			}
			require.Equal(t, 1, h.Pending("sink", "out"))
			require.Equal(t, 0, h.Pending("w", "in"))
			require.Equal(t, []string{"s0", "s1", "s2", "recv:in", "send:sink/out"}, h.Journal("w"))
			require.NoError(t, h.Result("w"))
		})
	}
}

func TestNondeterminism(t *testing.T) {
	ctx := context.Background()
	rename := false
	errs := make(chan error, 2)
	h := memory.NewHost(newClock(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		name := "a"
		if rename {
			name = "b"
		}
		if err := d.Step(ctx, name, func(context.Context) (any, error) { return 1, nil }, nil); err != nil {
			if ctx.Err() != nil {
				return err
			}
			errs <- err
			// after divergence the workflow continues live
			return d.Step(ctx, "finish", func(context.Context) (any, error) { return nil, nil }, nil)
		}
		_, err := d.Recv(ctx, "never", 0, nil)
		return err
	})
	h.CrashAfter("w", 0)
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	<-h.Crashed()
	rename = true
	require.NoError(t, h.Launch(ctx))
	wait(t, h, "w")
	require.ErrorIs(t, <-errs, core.ErrNondeterminism)
	require.Equal(t, []string{"finish"}, h.Journal("w"))
}

func TestRecvTimeoutWithFakeClock(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	got := make(chan bool, 1)
	h := memory.NewHost(clock, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		ok, err := d.Recv(ctx, "t", time.Hour, nil)
		got <- ok
		return err
	})
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	require.NoError(t, h.WaitIdle(ctx))
	clock.Advance(time.Hour)
	require.False(t, <-got)
	wait(t, h, "w")
	require.NoError(t, h.WaitIdle(ctx))
}

func TestStepErrorReplayedByMessage(t *testing.T) {
	ctx := context.Background()
	errs := make(chan error, 2)
	live := 0
	h := memory.NewHost(newClock(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		err := d.Step(ctx, "a", func(context.Context) (any, error) {
			live++
			return nil, errors.New("boom")
		}, nil)
		if ctx.Err() != nil {
			return err
		}
		errs <- err
		_, rerr := d.Recv(ctx, "x", 0, nil)
		return rerr
	})
	h.CrashAfter("w", 0)
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	<-h.Crashed()
	require.NoError(t, h.Launch(ctx))
	require.NoError(t, h.WaitIdle(ctx))
	require.EqualError(t, <-errs, "boom")
	require.Equal(t, 1, live)
	require.NoError(t, h.Close(ctx))
}

func TestCrashNow(t *testing.T) {
	ctx := context.Background()
	h := memory.NewHost(newClock(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		_, err := d.Recv(ctx, "x", 0, nil)
		return err
	})
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	require.NoError(t, h.WaitIdle(ctx))
	h.Crash()
	h.Crash()
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "late"}))
	require.NoError(t, h.Launch(ctx))
	require.NoError(t, h.Send(ctx, "w", "x", 1))
	require.NoError(t, h.Send(ctx, "late", "x", 1))
	wait(t, h, "w")
	wait(t, h, "late")
	_, err := h.Done("nope")
	require.ErrorIs(t, err, core.ErrNotFound)
	require.ErrorIs(t, h.Result("nope"), core.ErrNotFound)
	require.Nil(t, h.Journal("nope"))

	cctx, cancel := context.WithCancel(ctx)
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "busy"}))
	cancel()
	h2 := memory.NewHost(newClock(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		<-ctx.Done()
		return ctx.Err()
	})
	require.NoError(t, h2.Start(ctx, core.RunInput{WorkflowRunID: "busy"}))
	require.Error(t, h2.WaitIdle(cctx))
	require.NoError(t, h2.Close(ctx))
	require.NoError(t, h.Close(ctx))
	require.Error(t, h.Send(ctx, "w", "x", func() {}))
}

// TestCancel: a cancelled workflow ends (Done) and is not resumed after a
// crash, also when it was cancelled while the process was down; a
// workflow that returned cannot be cancelled.
func TestCancel(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	runs := map[string]int{}
	h := memory.NewHost(newClock(), func(ctx context.Context, d core.Durable, in core.RunInput) error {
		mu.Lock()
		runs[in.WorkflowRunID]++
		mu.Unlock()
		if in.WorkflowRunID == "quick" {
			return nil
		}
		_, err := d.Recv(ctx, "x", 0, nil)
		return err
	})
	for _, id := range []string{"w", "down", "quick"} {
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: id}))
	}
	wait(t, h, "quick")
	require.ErrorIs(t, h.Cancel(ctx, "quick"), core.ErrWorkflowRunEnded)
	require.NoError(t, h.WaitIdle(ctx))
	require.NoError(t, h.Cancel(ctx, "w"))
	wait(t, h, "w")
	require.Error(t, h.Result("w"))

	h.Crash()
	require.NoError(t, h.Cancel(ctx, "down"), "cancelled while no execution runs")
	wait(t, h, "down")
	require.NoError(t, h.Launch(ctx))
	require.NoError(t, h.Send(ctx, "w", "x", 1))
	require.NoError(t, h.WaitIdle(ctx))
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, map[string]int{"w": 1, "down": 1, "quick": 1}, runs, "nothing resumed")
	require.NoError(t, h.Close(ctx))
}
