//go:build integration

package cp_test

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	durabledbos "orc/internal/durable/dbos"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
	"orc/internal/transport/inproc"
)

// hostSender sends through the host of the moment.
type hostSender struct {
	h *atomic.Pointer[durabledbos.Host]
}

func (s hostSender) Send(ctx context.Context, run, topic string, msg any) error {
	return s.h.Load().Send(ctx, run, topic, msg)
}

// TestRecoveredRunGetsStoredResult: a job finishes in the store but its
// result message never reaches dbos.db; after a restart the recovered run
// ends at once with the stored result and the worker got the job once.
func TestRecoveredRunGetsStoredResult(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	jobs := storemem.NewJobs()
	aff := storemem.NewAffinity()
	hub := inproc.NewHub()
	var sent atomic.Int32
	var current atomic.Pointer[durabledbos.Host]
	reg := cp.NewRegistry(cp.RegistryDeps{Jobs: jobs, Events: storemem.NewJobEvents(), Results: hostSender{&current}, Server: hub, Clock: clock})
	disp := cp.NewDispatcher(cp.DispatcherDeps{Registry: reg, Jobs: jobs, Affinity: aff, Server: hub, Clock: clock})
	serveCtx, stop := context.WithCancel(ctx)
	served := make(chan struct{})
	go func() { _ = hub.Serve(serveCtx, reg); close(served) }()
	t.Cleanup(func() { stop(); <-served })
	worker := hub.Client()
	require.NoError(t, worker.Connect(ctx, core.WorkerInfo{ID: "a", Repos: []string{"org/api"}}))
	go func() {
		for {
			msg, err := worker.Recv(ctx)
			if err != nil {
				return
			}
			if msg.Job != nil {
				sent.Add(1)
			}
		}
	}()

	req := core.JobRequest{ID: "r1/1", WorkflowRunID: "r1", Kind: "shell",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}}
	started := make(chan struct{}, 4)
	results := make(chan core.JobResult, 4)
	wf := func(ctx context.Context, d core.Durable, _ core.RunInput) error {
		started <- struct{}{}
		res, err := disp.Run(ctx, d, req)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		results <- res
		return nil
	}
	open := func() *durabledbos.Host {
		h, err := durabledbos.New(ctx, durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(dir, "dbos.db")}, wf)
		require.NoError(t, err)
		current.Store(h)
		return h
	}

	first := open()
	require.NoError(t, first.Launch(ctx))
	require.NoError(t, first.Start(ctx, core.RunInput{WorkflowRunID: "r1", Input: map[string]any{}}))
	<-started
	require.Eventually(t, func() bool { return sent.Load() == 1 }, 10*time.Second, 10*time.Millisecond)
	// the job finishes in the store; the message is lost
	_, err := jobs.SetResult(ctx, req.ID, core.JobResult{Status: core.JobOK, Worker: "a"})
	require.NoError(t, err)
	require.NoError(t, first.Close(ctx))

	second := open()
	t.Cleanup(func() { _ = second.Close(ctx) })
	require.NoError(t, second.Launch(ctx))
	select {
	case res := <-results:
		require.Equal(t, core.JobOK, res.Status)
	case <-time.After(30 * time.Second):
		t.Fatal("the recovered run did not end with the stored result")
	}
	require.EqualValues(t, 1, sent.Load(), "the job is sent once")
}
