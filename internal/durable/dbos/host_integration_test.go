//go:build integration

package dbos_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	durabledbos "orc/internal/durable/dbos"
)

func newHost(t *testing.T, dir string, wf core.WorkflowFunc) *durabledbos.Host {
	t.Helper()
	h, err := durabledbos.New(context.Background(), durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(dir, "dbos.db")}, wf)
	require.NoError(t, err)
	require.NoError(t, h.Launch(context.Background()))
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	return h
}

func TestContract(t *testing.T) {
	contracttest.RunDurable(t, func(t *testing.T, wf core.WorkflowFunc) core.WorkflowHost {
		return newHost(t, t.TempDir(), wf)
	})
}

// TestNondeterminism restarts the host with a workflow that records
// different step names: the replay reports core.ErrNondeterminism, and the
// diverged execution can still run steps and send to its parent.
func TestNondeterminism(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	stepped := make(chan struct{})
	first := newHost(t, dir, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		if err := d.Step(ctx, "a", func(context.Context) (any, error) { return 1, nil }, nil); err != nil {
			return err
		}
		close(stepped)
		_, err := d.Recv(ctx, "never", 0, nil)
		return err
	})
	require.NoError(t, first.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	<-stepped
	require.NoError(t, first.Close(ctx))

	errs := make(chan error, 1)
	second := newHost(t, dir, func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		err := d.Step(ctx, "b", func(context.Context) (any, error) { return 1, nil }, nil)
		errs <- err
		var out int
		if err := d.Step(ctx, "finish", func(context.Context) (any, error) { return 7, nil }, &out); err != nil {
			return err
		}
		if _, err := d.Recv(ctx, "x", 0, nil); err == nil {
			t.Error("recv after divergence must fail")
		}
		if err := d.StartChild(ctx, core.RunInput{WorkflowRunID: "c"}); err == nil {
			t.Error("start child after divergence must fail")
		}
		return d.Send(ctx, "w", "self", out) // DBOS rejects sends to unknown workflows
	})
	require.ErrorIs(t, <-errs, core.ErrNondeterminism)
	require.NoError(t, second.Wait(ctx, "w"))
}

// TestGracefulStopKeepsWorkflowRuns: the context the host was created with
// ends (Ctrl-C of orc dev) and the host is closed while a workflow run waits;
// the workflow run stays pending, the next host recovers it and it finishes.
func TestGracefulStopKeepsWorkflowRuns(t *testing.T) {
	dir := t.TempDir()
	waiting := make(chan struct{})
	wf := func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		if err := d.Step(ctx, "a", func(context.Context) (any, error) { return 1, nil }, nil); err != nil {
			return err
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
		var msg string
		if _, err := d.Recv(ctx, "go", 0, &msg); err != nil {
			return err
		}
		return d.Step(ctx, "b", func(context.Context) (any, error) { return msg, nil }, nil)
	}
	sigCtx, interrupt := context.WithCancel(context.Background())
	first, err := durabledbos.New(sigCtx, durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(dir, "dbos.db")}, wf)
	require.NoError(t, err)
	require.NoError(t, first.Launch(sigCtx))
	require.NoError(t, first.Start(sigCtx, core.RunInput{WorkflowRunID: "w"}))
	<-waiting
	interrupt() // Ctrl-C: the process context ends before Close
	require.NoError(t, first.Close(context.Background()))

	second := newHost(t, dir, wf)
	ctx := context.Background()
	require.NoError(t, second.Send(ctx, "w", "go", "on"))
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	require.NoError(t, second.Wait(waitCtx, "w"), "the workflow run was recovered, not cancelled")
}

// TestSendToUnknownWorkflow: DBOS rejects a message to a workflow that does
// not exist; the error is core.ErrNotFound so callers drop the message.
func TestSendToUnknownWorkflow(t *testing.T) {
	ctx := context.Background()
	errs := make(chan error, 1)
	h := newHost(t, t.TempDir(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		errs <- d.Send(ctx, "missing", "t", 1)
		return nil
	})
	require.ErrorIs(t, h.Send(ctx, "missing", "t", 1), core.ErrNotFound)
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	require.ErrorIs(t, <-errs, core.ErrNotFound)
	require.NoError(t, h.Wait(ctx, "w"))
}

// TestWaitDeadline: Wait gives up at the deadline of its context instead
// of blocking on a workflow that never finishes.
func TestWaitDeadline(t *testing.T) {
	h := newHost(t, t.TempDir(), func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		_, err := d.Recv(ctx, "never", 0, nil)
		return err
	})
	require.NoError(t, h.Start(context.Background(), core.RunInput{WorkflowRunID: "w"}))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.Error(t, h.Wait(ctx, "w"))
	require.Less(t, time.Since(start), 10*time.Second)
}

// TestSendWakesRecv: a message sent by the same process wakes the waiting
// Recv at once. The poll interval is set far out so that only the local
// wakeup (patched DBOS) can deliver in time; unpatched DBOS on SQLite polls
// every second. Covers a send from outside a workflow (the registry
// delivering a job result) and from a workflow (a child notifying its parent).
func TestSendWakesRecv(t *testing.T) {
	ctx := context.Background()
	const budget = 200 * time.Millisecond
	received := make(chan string, 2)
	h, err := durabledbos.New(ctx, durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(t.TempDir(), "dbos.db"), PollInterval: time.Hour},
		func(ctx context.Context, d core.Durable, in core.RunInput) error {
			if in.WorkflowRunID == "sender" {
				return d.Send(ctx, "receiver", "fromwf", "b")
			}
			for _, topic := range []string{"outside", "fromwf"} {
				var got string
				if _, err := d.Recv(ctx, topic, time.Minute, &got); err != nil {
					return err
				}
				received <- got
			}
			return nil
		})
	require.NoError(t, err)
	require.NoError(t, h.Launch(ctx))
	t.Cleanup(func() { _ = h.Close(ctx) })

	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "receiver"}))
	await := func(want string, send func()) time.Duration {
		time.Sleep(100 * time.Millisecond) // let the receiver block in Recv
		start := time.Now()
		send()
		select {
		case got := <-received:
			require.Equal(t, want, got)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s not received", want)
		}
		return time.Since(start)
	}
	require.Less(t, await("a", func() { require.NoError(t, h.Send(ctx, "receiver", "outside", "a")) }), budget)
	require.Less(t, await("b", func() { require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "sender"})) }), budget)
	require.NoError(t, h.Wait(ctx, "receiver"))
	require.NoError(t, h.Wait(ctx, "sender"))
}

// TestCancel: a cancelled workflow is interrupted at once (also in a Recv
// without timeout) and a restarted host does not recover it; a workflow
// that returned cannot be cancelled.
func TestCancel(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	parked := make(chan struct{}, 1)
	resumed := make(chan struct{}, 1)
	wf := func(ctx context.Context, d core.Durable, in core.RunInput) error {
		if in.WorkflowRunID == "quick" {
			return nil
		}
		if err := d.Step(ctx, "a", func(context.Context) (any, error) { return nil, nil }, nil); err != nil {
			return err
		}
		select {
		case parked <- struct{}{}:
		default:
			resumed <- struct{}{}
		}
		_, err := d.Recv(ctx, "go", 0, nil)
		return err
	}
	first, err := durabledbos.New(ctx, durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(dir, "dbos.db")}, wf)
	require.NoError(t, err)
	require.NoError(t, first.Launch(ctx))
	require.NoError(t, first.Start(ctx, core.RunInput{WorkflowRunID: "quick"}))
	require.NoError(t, first.Wait(ctx, "quick"))
	require.ErrorIs(t, first.Cancel(ctx, "quick"), core.ErrWorkflowRunEnded)
	require.ErrorIs(t, first.Cancel(ctx, "missing"), core.ErrNotFound)

	require.NoError(t, first.Start(ctx, core.RunInput{WorkflowRunID: "w"}))
	<-parked
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	require.NoError(t, first.Cancel(cctx, "w"))
	require.NoError(t, first.Cancel(cctx, "w"), "idempotent")
	require.Error(t, first.Wait(cctx, "w"))
	require.NoError(t, first.Close(ctx))

	second := newHost(t, dir, wf)
	require.NoError(t, second.Send(ctx, "w", "go", 1))
	select {
	case <-resumed:
		t.Fatal("a cancelled workflow was recovered")
	case <-time.After(500 * time.Millisecond):
	}
	require.ErrorIs(t, second.Cancel(ctx, "quick"), core.ErrWorkflowRunEnded)
}

// TestSynchronousFull reads the pragma on several connections of the pool at
// once, after the host has run a workflow run.
func TestSynchronousFull(t *testing.T) {
	ctx := context.Background()
	h := newHost(t, t.TempDir(), func(context.Context, core.Durable, core.RunInput) error { return nil })
	require.NoError(t, h.Start(ctx, core.RunInput{WorkflowRunID: "r1"}))
	require.NoError(t, h.Wait(ctx, "r1"))
	pool := h.Pool()
	require.NotNil(t, pool)
	var conns []*sql.Conn
	for range 4 {
		conn, err := pool.Conn(ctx)
		require.NoError(t, err)
		conns = append(conns, conn)
		var v int
		require.NoError(t, conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&v))
		require.Equal(t, 2, v)
	}
	for _, c := range conns {
		require.NoError(t, c.Close())
	}
}
