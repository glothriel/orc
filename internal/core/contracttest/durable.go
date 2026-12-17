package contracttest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// NewHostFunc builds a WorkflowHost running wf. Recv timeouts must elapse
// in real time (or the factory must arrange for them to fire).
type NewHostFunc func(t *testing.T, wf core.WorkflowFunc) core.WorkflowHost

type stepOut struct {
	N    int
	Text string
}

// RunDurable runs the Durable/WorkflowHost battery.
func RunDurable(t *testing.T, newHost NewHostFunc) {
	t.Helper()
	ctx := context.Background()

	t.Run("step result and error", func(t *testing.T) {
		got := make(chan stepOut, 1)
		errs := make(chan error, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			var out stepOut
			if err := d.Step(ctx, "a", func(context.Context) (any, error) { return stepOut{N: 7, Text: "x"}, nil }, &out); err != nil {
				return err
			}
			got <- out
			errs <- d.Step(ctx, "b", func(context.Context) (any, error) { return nil, core.ErrAffinityLost }, nil)
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		require.Equal(t, stepOut{N: 7, Text: "x"}, <-got)
		require.ErrorContains(t, <-errs, core.ErrAffinityLost.Error())
	})

	t.Run("start is idempotent", func(t *testing.T) {
		var runs atomic.Int32
		release := make(chan struct{})
		done := make(chan struct{}, 2)
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			runs.Add(1)
			<-release
			done <- struct{}{}
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		close(release)
		<-done
		require.Equal(t, int32(1), runs.Load())
	})

	t.Run("send from host and recv", func(t *testing.T) {
		got := make(chan stepOut, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			var msg stepOut
			ok, err := d.Recv(ctx, "topic", time.Hour, &msg)
			if err != nil || !ok {
				return err
			}
			got <- msg
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		require.NoError(t, h.Send(ctx, "w1", "topic", stepOut{N: 1}))
		require.Equal(t, stepOut{N: 1}, <-got)
	})

	t.Run("recv timeout", func(t *testing.T) {
		got := make(chan bool, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			ok, err := d.Recv(ctx, "never", time.Millisecond, nil)
			got <- ok
			return err
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		require.False(t, <-got)
	})

	t.Run("recv without waiting", func(t *testing.T) {
		got := make(chan stepOut, 2)
		sent := make(chan struct{})
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			var msg stepOut
			ok, err := d.Recv(ctx, "topic", -1, &msg)
			if err != nil || ok {
				return fmt.Errorf("first recv: ok %v: %w", ok, err)
			}
			got <- msg
			<-sent
			if ok, err := d.Recv(ctx, "topic", -1, &msg); err != nil || !ok {
				return fmt.Errorf("second recv: ok %v: %w", ok, err)
			}
			got <- msg
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		require.Equal(t, stepOut{}, <-got, "nothing pending: no wait")
		require.NoError(t, h.Send(ctx, "w1", "topic", stepOut{N: 2}))
		close(sent)
		require.Equal(t, stepOut{N: 2}, <-got, "a pending message is taken")
	})

	t.Run("cancel stops a workflow for good", func(t *testing.T) {
		parked := make(chan struct{})
		woke := make(chan struct{}, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
			if err := d.Step(ctx, "a", func(context.Context) (any, error) { return nil, nil }, nil); err != nil {
				return err
			}
			close(parked)
			if _, err := d.Recv(ctx, "topic", 0, nil); err != nil {
				return err
			}
			woke <- struct{}{}
			return nil
		})
		require.ErrorIs(t, h.Cancel(ctx, "unknown"), core.ErrNotFound)
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w1"}))
		<-parked
		require.NoError(t, h.Cancel(ctx, "w1"), "interrupts the parked execution and waits for it")
		require.NoError(t, h.Cancel(ctx, "w1"), "cancelling again does nothing")
		require.NoError(t, h.Send(ctx, "w1", "topic", stepOut{N: 1}))
		select {
		case <-woke:
			t.Fatal("a cancelled workflow received a message")
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("child with concurrency starts", func(t *testing.T) {
		got := make(chan core.ChildResult, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, in core.RunInput) error {
			if in.ParentID != "" {
				return d.Send(ctx, in.ParentID, core.TopicChild, core.ChildResult{WorkflowRunID: in.WorkflowRunID, Status: core.WorkflowRunSuccess})
			}
			child := core.RunInput{WorkflowRunID: in.WorkflowRunID + "/c", ParentID: in.WorkflowRunID, Concurrency: &core.Concurrency{Max: 2, OnLimit: core.ConcurrencyQueue, Partition: in.WorkflowRunID + "/n"}}
			if err := d.StartChild(ctx, child); err != nil {
				return err
			}
			var res core.ChildResult
			if _, err := d.Recv(ctx, core.TopicChild, time.Hour, &res); err != nil {
				return err
			}
			got <- res
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "p"}))
		require.Equal(t, "p/c", (<-got).WorkflowRunID)
	})

	t.Run("child sends to parent", func(t *testing.T) {
		got := make(chan core.ChildResult, 1)
		h := newHost(t, func(ctx context.Context, d core.Durable, in core.RunInput) error {
			if in.ParentID != "" {
				return d.Send(ctx, in.ParentID, core.TopicChild, core.ChildResult{WorkflowRunID: in.WorkflowRunID, Key: in.Key, Status: core.WorkflowRunSuccess})
			}
			child := core.RunInput{WorkflowRunID: in.WorkflowRunID + "/c", ParentID: in.WorkflowRunID, Key: "k"}
			if err := d.StartChild(ctx, child); err != nil {
				return err
			}
			if err := d.StartChild(ctx, core.RunInput{WorkflowRunID: in.WorkflowRunID + "/c", ParentID: in.WorkflowRunID, Key: "k"}); err != nil {
				return err
			}
			var res core.ChildResult
			if _, err := d.Recv(ctx, core.TopicChild, time.Hour, &res); err != nil {
				return err
			}
			got <- res
			return nil
		})
		require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "p"}))
		res := <-got
		require.Equal(t, "p/c", res.WorkflowRunID)
		require.Equal(t, "k", res.Key)
		require.Equal(t, core.WorkflowRunSuccess, res.Status)
	})
}
