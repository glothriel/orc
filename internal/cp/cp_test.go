package cp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/cp"
	durablemem "orc/internal/durable/memory"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
	"orc/internal/transport/inproc"
)

type fixture struct {
	ctx      context.Context //nolint:containedctx // test lifetime
	clock    *sysmem.Clock
	jobs     *storemem.Jobs
	events   *storemem.JobEvents
	hub      *inproc.Hub
	host     *durablemem.Host
	registry *cp.Registry
	disp     *cp.Dispatcher
	aff      *storemem.Affinity
	results  chan core.JobResult
	errs     chan error
}

// newFixture runs a CP whose workflows run one job each (request from input).
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		ctx: context.Background(), clock: sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		jobs: storemem.NewJobs(), events: storemem.NewJobEvents(), hub: inproc.NewHub(), aff: storemem.NewAffinity(),
		results: make(chan core.JobResult, 10), errs: make(chan error, 10),
	}
	f.host = durablemem.NewHost(f.clock, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		var req core.JobRequest
		b, _ := json.Marshal(in.Input["req"])
		_ = json.Unmarshal(b, &req)
		if in.Input["interrupted"] == true {
			d = interrupted{d}
		}
		res, err := f.disp.Run(ctx, d, req)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			f.errs <- err
			return nil
		}
		f.results <- res
		return nil
	})
	f.registry = cp.NewRegistry(cp.RegistryDeps{Jobs: f.jobs, Events: f.events, Results: f.host, Server: f.hub, Clock: f.clock})
	f.disp = cp.NewDispatcher(cp.DispatcherDeps{Registry: f.registry, Jobs: f.jobs, Affinity: f.aff, Server: f.hub, Clock: f.clock})
	ctx, cancel := context.WithCancel(f.ctx)
	served := make(chan struct{})
	go func() { _ = f.hub.Serve(ctx, f.registry); close(served) }()
	t.Cleanup(func() {
		cancel()
		<-served
		_ = f.host.Close(context.Background())
	})
	return f
}

func (f *fixture) worker(t *testing.T, id string, repos ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: id, Repos: repos, Agents: []string{"claude"}}))
	return c
}

func (f *fixture) agentWorker(t *testing.T, id string, agents ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: id, Repos: []string{"org/api"}, Agents: agents}))
	return c
}

func agentReq(id, agent string, extra map[string]any) core.JobRequest {
	p := map[string]any{"agent": agent}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return core.JobRequest{ID: id, WorkflowRunID: "i" + id, Kind: "agent", Params: b,
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}}}}
}

func (f *fixture) start(t *testing.T, workflowRun string, req core.JobRequest) {
	t.Helper()
	require.NoError(t, f.host.Start(f.ctx, core.RunInput{WorkflowRunID: workflowRun, Input: map[string]any{"req": req}}))
}

func recvJob(t *testing.T, c *inproc.Client) core.Job {
	t.Helper()
	msg, err := c.Recv(context.Background())
	require.NoError(t, err)
	require.NotNil(t, msg.Job)
	return *msg.Job
}

func result(c *inproc.Client, jobID string, res core.JobResult) error {
	return c.Send(context.Background(), core.WorkerMessage{Result: &core.JobMessageResult{JobID: jobID, Result: res}})
}

func TestDispatchAndResult(t *testing.T) {
	f := newFixture(t)
	busy := f.worker(t, "a-busy", "org/api")
	require.NoError(t, busy.Send(f.ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{ActiveJobs: 3}}))
	free := f.worker(t, "b-free", "org/api", "org/web")
	f.worker(t, "c-web", "org/web")

	req := core.JobRequest{ID: "i/check/1", WorkflowRunID: "i", Kind: "shell", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "x"}}}, Params: json.RawMessage(`{"cmd":"true"}`)}
	f.start(t, "i", req)
	job := recvJob(t, free)
	require.Equal(t, "i/check/1", job.ID)
	require.Equal(t, "b-free", job.Worker)
	require.JSONEq(t, `{"cmd":"true"}`, string(job.Params))

	require.NoError(t, free.Send(f.ctx, core.WorkerMessage{Accepted: job.ID}))
	ev := core.JobEvent{JobID: job.ID, Seq: 1, Kind: "shell_output", Data: json.RawMessage(`{}`)}
	require.NoError(t, free.Send(f.ctx, core.WorkerMessage{Event: &ev}))
	require.NoError(t, free.Send(f.ctx, core.WorkerMessage{Event: &ev}), "duplicate events are ignored")
	require.NoError(t, result(free, job.ID, core.JobResult{Status: core.JobOK, Port: "pass"}))
	res := <-f.results
	require.Equal(t, core.JobOK, res.Status)
	require.Equal(t, "b-free", res.Worker)
	stored, err := f.events.After(f.ctx, job.ID, 0)
	require.NoError(t, err)
	require.Len(t, stored, 1)

	// duplicate result: stored once, delivered again (harmless)
	require.NoError(t, result(free, job.ID, core.JobResult{Status: core.JobFailed}))
	got, err := f.jobs.Get(f.ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, core.JobOK, got.Result.Status)

	// the next job of the same workflow run and repo follows the affinity
	require.NoError(t, busy.Send(f.ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{ActiveJobs: 0}}))
	f.start(t, "i2", core.JobRequest{ID: "i/push/1", WorkflowRunID: "i", Kind: "git.push", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "x"}}}})
	require.Equal(t, "b-free", recvJob(t, free).Worker)
	// explicit worker (session continuation) wins
	f.start(t, "i3", core.JobRequest{ID: "j/agent/1", WorkflowRunID: "j", Kind: "agent", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "x"}}}, Params: json.RawMessage(`{"worker":"a-busy"}`)})
	require.Equal(t, "a-busy", recvJob(t, busy).Worker)

	workers := f.registry.Workers()
	require.Len(t, workers, 3)
	require.Equal(t, "a-busy", workers[0].ID)
	require.True(t, workers[0].Connected)
}

// TestMultiRepoAffinity: a workspace follows the worker of its worktrees on
// branches, not of its base checkouts or the least busy worker; every
// repository of a job is recorded (release reaches every worker used).
func TestMultiRepoAffinity(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/specs", "org/api", "org/web")
	require.NoError(t, a.Send(f.ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{ActiveJobs: 5}}))
	b := f.worker(t, "b", "org/specs", "org/api", "org/web")

	// the workflow run's web checkout of the base lands on the free worker b
	f.start(t, "1", core.JobRequest{ID: "i/look/1", WorkflowRunID: "i", Kind: "agent",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", ReadOnly: true}}}})
	require.Equal(t, "b", recvJob(t, b).Worker)
	// the spec worktree is pinned to a (session continuation)
	f.start(t, "2", core.JobRequest{ID: "i/plan/1", WorkflowRunID: "i", Kind: "agent", Params: json.RawMessage(`{"worker":"a"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/specs", Branch: "spec/1"}, {Repo: "org/api", ReadOnly: true}}}})
	require.Equal(t, "a", recvJob(t, a).Worker)
	// spec branch + web base: the branch worktree decides
	f.start(t, "3", core.JobRequest{ID: "i/write/1", WorkflowRunID: "i", Kind: "agent",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", ReadOnly: true}, {Repo: "org/specs", Branch: "spec/1"}}}})
	require.Equal(t, "a", recvJob(t, a).Worker)
	// only base checkouts: the least busy worker
	f.start(t, "4", core.JobRequest{ID: "i/look/2", WorkflowRunID: "i", Kind: "agent",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", ReadOnly: true}}}})
	require.Equal(t, "b", recvJob(t, b).Worker)
	// both workers hold checkouts of the workflow run: the release reaches both
	workers, err := f.aff.Workers(f.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, workers)
}

// TestWorkerRepoPattern: a worker declaring org/* serves every repository of
// org, not of another organization.
func TestWorkerRepoPattern(t *testing.T) {
	f := newFixture(t)
	f.start(t, "1", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "shell",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/new", Branch: "b"}, {Repo: "other/x", ReadOnly: true}}}})
	require.NoError(t, f.host.WaitIdle(f.ctx))
	f.worker(t, "org-only", "org/*")
	e := f.worker(t, "both", "org/*", "other/x")
	require.Equal(t, "both", recvJob(t, e).Worker)
}

func TestUnassignedJobWaitsForWorker(t *testing.T) {
	f := newFixture(t)
	f.start(t, "i", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "shell", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}, {Repo: "org/web", ReadOnly: true}}}})
	require.NoError(t, f.host.WaitIdle(f.ctx))
	unassigned, err := f.jobs.Unfinished(f.ctx, "")
	require.NoError(t, err)
	require.Len(t, unassigned, 1)

	f.worker(t, "only-api", "org/api")
	both := f.worker(t, "both", "org/api", "org/web")
	job := recvJob(t, both)
	require.Equal(t, "both", job.Worker)
	require.NoError(t, result(both, job.ID, core.JobResult{Status: core.JobOK}))
	require.Equal(t, core.JobOK, (<-f.results).Status)
}

func TestReconnectResendsUnfinished(t *testing.T) {
	f := newFixture(t)
	e := f.worker(t, "e", "org/api")
	f.start(t, "i", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "shell", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}})
	first := recvJob(t, e)
	require.NoError(t, e.Close())
	e = f.worker(t, "e", "org/api")
	again := recvJob(t, e)
	require.Equal(t, first.ID, again.ID)
	require.NoError(t, result(e, again.ID, core.JobResult{Status: core.JobOK}))
	require.Equal(t, core.JobOK, (<-f.results).Status)
}

// TestCancelJob: a cancelled job gets an error result, its worker is asked
// to stop it, it is not sent again on reconnect and the worker's late
// result is ignored; unknown and finished jobs are left alone.
func TestCancelJob(t *testing.T) {
	f := newFixture(t)
	e := f.worker(t, "e", "org/api")
	f.start(t, "i", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "agent", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}})
	job := recvJob(t, e)
	require.NoError(t, f.host.Cancel(f.ctx, "i"))

	require.NoError(t, f.disp.Cancel(f.ctx, job.ID))
	msg, err := e.Recv(f.ctx)
	require.NoError(t, err)
	require.Equal(t, job.ID, msg.Cancel)
	stored, err := f.jobs.Get(f.ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, core.JobError, stored.Result.Status)
	require.NoError(t, f.disp.Cancel(f.ctx, job.ID), "a finished job is left alone")
	require.NoError(t, f.disp.Cancel(f.ctx, "unknown/x/1"))

	require.NoError(t, result(e, job.ID, core.JobResult{Status: core.JobOK}))
	stored, err = f.jobs.Get(f.ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, core.JobError, stored.Result.Status, "the late result is ignored")
	unfinished, err := f.jobs.Unfinished(f.ctx, "e")
	require.NoError(t, err)
	require.Empty(t, unfinished, "not sent again")
}

// TestCancelJobDeliversResult: the cancellation of a job is delivered to
// the workflow run waiting for it (an interrupt cuts the job short).
func TestCancelJobDeliversResult(t *testing.T) {
	f := newFixture(t)
	e := f.worker(t, "e", "org/api")
	f.start(t, "i", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "agent", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}})
	job := recvJob(t, e)
	require.NoError(t, f.disp.Cancel(f.ctx, job.ID))
	res := <-f.results
	require.Equal(t, core.JobError, res.Status)
	require.Equal(t, "cancelled", res.Error)
	msg, err := e.Recv(f.ctx)
	require.NoError(t, err)
	require.Equal(t, job.ID, msg.Cancel)
}

// interrupted is the Durable of an interrupted workflow run: Recv refuses to
// wait (core.ErrInterrupted).
type interrupted struct{ core.Durable }

func (interrupted) Recv(context.Context, string, time.Duration, any) (bool, error) {
	return false, core.ErrInterrupted
}

// TestRunInterrupted: a workflow run interrupted when it would wait for the
// result cancels its job (the worker is asked to stop it) and gets an error.
func TestRunInterrupted(t *testing.T) {
	f := newFixture(t)
	e := f.worker(t, "e", "org/api")
	req := core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "agent", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}}
	require.NoError(t, f.host.Start(f.ctx, core.RunInput{WorkflowRunID: "i", Input: map[string]any{"req": req, "interrupted": true}}))
	job := recvJob(t, e)
	res := <-f.results
	require.Equal(t, core.JobError, res.Status)
	require.Contains(t, res.Error, core.ErrInterrupted.Error())
	msg, err := e.Recv(f.ctx)
	require.NoError(t, err)
	require.Equal(t, job.ID, msg.Cancel)
	stored, err := f.jobs.Get(f.ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, core.JobError, stored.Result.Status)
}

func TestLostWorker(t *testing.T) {
	f := newFixture(t)
	e := f.worker(t, "e", "org/api")
	f.start(t, "i", core.JobRequest{ID: "i/a/1", WorkflowRunID: "i", Kind: "shell", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}})
	recvJob(t, e)
	// still connected: a Recv timeout only checks
	require.NoError(t, f.host.WaitIdle(f.ctx))
	f.clock.Advance(10 * time.Minute)
	require.NoError(t, f.host.WaitIdle(f.ctx))
	require.NoError(t, e.Close())
	f.clock.Advance(10 * time.Minute)
	res := <-f.results
	require.Equal(t, core.JobError, res.Status)
	require.Contains(t, res.Error, core.ErrAffinityLost.Error())
}

func TestStoreErrors(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	jobs := mocks.NewMockJobStore(ctrl)
	events := mocks.NewMockJobEventStore(ctrl)
	sender := mocks.NewMockWorkflowHost(ctrl)
	server := mocks.NewMockWorkerServer(ctrl)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	r := cp.NewRegistry(cp.RegistryDeps{Jobs: jobs, Events: events, Results: sender, Server: server, Clock: clock})
	boom := errors.New("boom")

	jobs.EXPECT().Unfinished(gomock.Any(), "e").Return(nil, boom)
	require.ErrorIs(t, r.Connected(ctx, core.WorkerInfo{ID: "e"}), boom)
	jobs.EXPECT().Unfinished(gomock.Any(), "e").Return(nil, nil)
	jobs.EXPECT().Unfinished(gomock.Any(), "").Return(nil, boom)
	require.ErrorIs(t, r.Connected(ctx, core.WorkerInfo{ID: "e"}), boom)
	jobs.EXPECT().Unfinished(gomock.Any(), "e").Return([]core.Job{{ID: "j"}}, nil)
	jobs.EXPECT().Unfinished(gomock.Any(), "").Return([]core.Job{{ID: "k"}}, nil)
	jobs.EXPECT().Put(gomock.Any(), gomock.Any()).Return(boom)
	require.ErrorIs(t, r.Connected(ctx, core.WorkerInfo{ID: "e"}), boom)
	jobs.EXPECT().Unfinished(gomock.Any(), "e").Return([]core.Job{{ID: "j"}}, nil)
	jobs.EXPECT().Unfinished(gomock.Any(), "").Return(nil, nil)
	server.EXPECT().SendTo(gomock.Any(), "e", gomock.Any()).Return(boom)
	require.ErrorIs(t, r.Connected(ctx, core.WorkerInfo{ID: "e"}), boom)

	events.EXPECT().Append(gomock.Any(), gomock.Any()).Return(boom)
	require.ErrorIs(t, r.Message(ctx, "e", core.WorkerMessage{Event: &core.JobEvent{}}), boom)
	msg := core.WorkerMessage{Result: &core.JobMessageResult{JobID: "j"}}
	jobs.EXPECT().SetResult(gomock.Any(), "j", gomock.Any()).Return(false, boom)
	require.ErrorIs(t, r.Message(ctx, "e", msg), boom)
	jobs.EXPECT().SetResult(gomock.Any(), "j", gomock.Any()).Return(true, nil)
	jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, boom)
	require.ErrorIs(t, r.Message(ctx, "e", msg), boom)
	jobs.EXPECT().SetResult(gomock.Any(), "j", gomock.Any()).Return(true, nil)
	jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{ID: "j", WorkflowRunID: "i", Result: &core.JobResult{}}, nil)
	sender.EXPECT().Send(gomock.Any(), "i", "job:j", gomock.Any()).Return(boom)
	require.ErrorIs(t, r.Message(ctx, "e", msg), boom)
	// an unknown workflow run (DBOS NonExistentWorkflow) is dropped, not retried
	jobs.EXPECT().SetResult(gomock.Any(), "j", gomock.Any()).Return(true, nil)
	jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{ID: "j", WorkflowRunID: "i", Result: &core.JobResult{}}, nil)
	sender.EXPECT().Send(gomock.Any(), "i", "job:j", gomock.Any()).Return(fmt.Errorf("send: %w", core.ErrNotFound))
	require.NoError(t, r.Message(ctx, "e", msg))
	// a result of an untracked (fire-and-forget) job is dropped
	jobs.EXPECT().SetResult(gomock.Any(), "j", gomock.Any()).Return(false, fmt.Errorf("job j: %w", core.ErrNotFound))
	require.NoError(t, r.Message(ctx, "e", msg))
	r.Disconnected(ctx, "unknown")
	require.NoError(t, r.Message(ctx, "unknown", core.WorkerMessage{Heartbeat: &core.Heartbeat{}}))
}

func TestDispatchErrors(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	jobs := mocks.NewMockJobStore(ctrl)
	aff := mocks.NewMockAffinityStore(ctrl)
	server := mocks.NewMockWorkerServer(ctrl)
	d := mocks.NewMockDurable(ctrl)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	reg := cp.NewRegistry(cp.RegistryDeps{Clock: clock})
	disp := cp.NewDispatcher(cp.DispatcherDeps{Registry: reg, Jobs: jobs, Affinity: aff, Server: server, Clock: clock})
	d.EXPECT().Step(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, fn core.StepFunc, _ any) error {
			_, err := fn(ctx)
			return err
		}).AnyTimes()
	boom := errors.New("boom")
	req := core.JobRequest{ID: "j", WorkflowRunID: "i", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}}
	tests := []struct {
		name  string
		setup func()
		req   core.JobRequest
	}{
		{"get", func() { jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, boom) }, req},
		{"bad params", func() { jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound) },
			core.JobRequest{ID: "j", Params: json.RawMessage(`[`)}},
		{"affinity", func() {
			jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("", boom)
		}, req},
		{"put", func() {
			jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("e", nil)
			jobs.EXPECT().Put(gomock.Any(), gomock.Any()).Return(boom)
		}, req},
		{"worktrees on different workers", func() {
			jobs.EXPECT().Get(gomock.Any(), "j2").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("e1", nil)
			aff.EXPECT().Get(gomock.Any(), "i", "org/web").Return("e2", nil)
		}, core.JobRequest{ID: "j2", WorkflowRunID: "i", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}, {Repo: "org/web", Branch: "b"}}}}},
		{"branch affinity load", func() {
			jobs.EXPECT().Get(gomock.Any(), "j4").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("", boom)
		}, core.JobRequest{ID: "j4", WorkflowRunID: "i", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}}},
		{"put affinity", func() {
			jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("e", nil)
			jobs.EXPECT().Put(gomock.Any(), gomock.Any()).Return(nil)
			aff.EXPECT().Put(gomock.Any(), "i", "sandbox", "e").Return(nil)
			aff.EXPECT().Put(gomock.Any(), "i", "org/api", "e").Return(boom)
		}, req},
		{"put sandbox affinity", func() {
			jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "i", "org/api").Return("e", nil)
			jobs.EXPECT().Put(gomock.Any(), gomock.Any()).Return(nil)
			aff.EXPECT().Put(gomock.Any(), "i", "sandbox", "e").Return(boom)
		}, req},
		{"load sandbox affinity", func() {
			jobs.EXPECT().Get(gomock.Any(), "j5").Return(core.Job{}, core.ErrNotFound)
			aff.EXPECT().Get(gomock.Any(), "owner", "sandbox").Return("", boom)
		}, core.JobRequest{ID: "j5", WorkflowRunID: "i", SandboxRunID: "owner"}},
		{"send", func() {
			jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{ID: "j", Worker: "e"}, nil)
			server.EXPECT().SendTo(gomock.Any(), "e", gomock.Any()).Return(boom)
		}, req},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()
			_, err := disp.Run(ctx, d, tt.req)
			require.Error(t, err)
		})
	}
	d.EXPECT().Recv(gomock.Any(), "job:k", gomock.Any(), gomock.Any()).Return(false, boom)
	jobs.EXPECT().Get(gomock.Any(), "k").Return(core.Job{ID: "k"}, nil).Times(2) // dispatch, redeliver
	_, err := disp.Run(ctx, d, core.JobRequest{ID: "k"})
	require.ErrorIs(t, err, boom)
	d.EXPECT().Recv(gomock.Any(), "job:k", gomock.Any(), gomock.Any()).Return(false, nil)
	jobs.EXPECT().Get(gomock.Any(), "k").Return(core.Job{ID: "k"}, nil).Times(2) // dispatch, redeliver
	jobs.EXPECT().Get(gomock.Any(), "k").Return(core.Job{}, boom)
	_, err = disp.Run(ctx, d, core.JobRequest{ID: "k"})
	require.ErrorIs(t, err, boom)
}

type centralStub map[string]string

func (c centralStub) Read(_ context.Context, repo string) ([]byte, bool, error) {
	s, ok := c[repo]
	return []byte(s), ok, nil
}

func TestDispatchStoresManifest(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	jobs := mocks.NewMockJobStore(ctrl)
	aff := mocks.NewMockAffinityStore(ctrl)
	server := mocks.NewMockWorkerServer(ctrl)
	d := mocks.NewMockDurable(ctrl)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	disp := cp.NewDispatcher(cp.DispatcherDeps{Registry: cp.NewRegistry(cp.RegistryDeps{Clock: clock}), Jobs: jobs, Affinity: aff, Server: server, Clock: clock,
		Manifests: centralStub{"org/api": "base: main\n"}})
	d.EXPECT().Step(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, fn core.StepFunc, _ any) error {
			_, err := fn(ctx)
			return err
		})
	d.EXPECT().Recv(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(true, nil)
	jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{}, core.ErrNotFound)
	jobs.EXPECT().Get(gomock.Any(), "j").Return(core.Job{ID: "j"}, nil) // redeliver
	var stored core.Job
	jobs.EXPECT().Put(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, j core.Job) error { stored = j; return nil })
	req := core.JobRequest{ID: "j", WorkflowRunID: "i", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api"}, {Repo: "org/web", Manifest: "stale"}}}}
	_, err := disp.Run(ctx, d, req)
	require.NoError(t, err)
	require.Equal(t, "base: main\n", stored.Workspace.Repos[0].Manifest)
	require.Empty(t, stored.Workspace.Repos[1].Manifest)
	require.Equal(t, "stale", req.Workspace.Repos[1].Manifest, "the request is not modified")
}

func TestAgentsChoice(t *testing.T) {
	f := newFixture(t)
	both := f.agentWorker(t, "a-both", "claude", "codex")
	only := f.agentWorker(t, "b-claude", "claude")
	f.start(t, "1", agentReq("c1", "codex", nil))
	require.Equal(t, "a-both", recvJob(t, both).Worker)
	// a-both has one more active job reported: claude goes to the idle worker
	require.NoError(t, both.Send(f.ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{ActiveJobs: 1}}))
	require.Eventually(t, func() bool {
		for _, e := range f.registry.Workers() {
			if e.ID == "a-both" && e.ActiveJobs == 1 {
				return true
			}
		}
		return false
	}, time.Second, time.Millisecond)
	f.start(t, "2", agentReq("c2", "claude", nil))
	require.Equal(t, "b-claude", recvJob(t, only).Worker)
}

func TestAgentsMissingWaitsForWorker(t *testing.T) {
	f := newFixture(t)
	only := f.agentWorker(t, "claude-only", "claude")
	f.start(t, "1", agentReq("c1", "codex", nil))
	require.NoError(t, f.host.WaitIdle(f.ctx))
	unassigned, err := f.jobs.Unfinished(f.ctx, "")
	require.NoError(t, err)
	require.Len(t, unassigned, 1)
	_ = only
	codex := f.agentWorker(t, "codex", "codex")
	require.Equal(t, "codex", recvJob(t, codex).Worker)
}

// TestAgentsUnnamed: a job without agent goes to any worker that has one.
func TestAgentsUnnamed(t *testing.T) {
	f := newFixture(t)
	f.agentWorker(t, "a-none")
	codex := f.agentWorker(t, "b-codex", "codex")
	f.start(t, "1", agentReq("c1", "", nil))
	require.Equal(t, "b-codex", recvJob(t, codex).Worker)
	f.start(t, "2", agentReq("c2", "", map[string]any{"worker": "a-none"}))
	require.ErrorContains(t, <-f.errs, "worker a-none has no agents")
}

func TestAgentsRequestedWorkerLacksAgent(t *testing.T) {
	f := newFixture(t)
	f.agentWorker(t, "e", "claude")
	f.start(t, "1", agentReq("c1", "codex", map[string]any{"worker": "e"}))
	require.ErrorContains(t, <-f.errs, "worker e has no agent codex")
}

func TestAgentIgnoredForOtherKinds(t *testing.T) {
	f := newFixture(t)
	e := f.agentWorker(t, "e", "claude")
	req := agentReq("c1", "codex", nil)
	req.Kind = "shell"
	f.start(t, "1", req)
	require.Equal(t, "e", recvJob(t, e).Worker)
}

func (f *fixture) imageWorker(t *testing.T, id string, images ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: id, Repos: []string{"org/api"}, Images: images}))
	return c
}

func imageReq(id, image string, extra map[string]any) core.JobRequest {
	req := agentReq(id, "", extra)
	req.Kind = "shell"
	req.Image = image
	return req
}

func TestImageChoice(t *testing.T) {
	f := newFixture(t)
	plain := f.imageWorker(t, "a-default", "default")
	gpu := f.imageWorker(t, "b-gpu", "default", "gpu")
	f.start(t, "1", imageReq("c1", "gpu", nil))
	require.Equal(t, "b-gpu", recvJob(t, gpu).Worker)
	f.start(t, "2", imageReq("c2", "default", nil))
	require.Equal(t, "a-default", recvJob(t, plain).Worker)
}

func TestImageHostWorkerAcceptsAll(t *testing.T) {
	f := newFixture(t)
	host := f.imageWorker(t, "host")
	f.start(t, "1", imageReq("c1", "gpu", nil))
	require.Equal(t, "host", recvJob(t, host).Worker)
}

func TestImageNoWorkerHasIt(t *testing.T) {
	f := newFixture(t)
	f.imageWorker(t, "e", "default")
	f.start(t, "1", imageReq("c1", "gpu", nil))
	require.ErrorContains(t, <-f.errs, `no worker has image "gpu"`)
}

func TestImageUnknownWorkersWait(t *testing.T) {
	f := newFixture(t)
	f.start(t, "1", imageReq("c1", "gpu", nil))
	require.NoError(t, f.host.WaitIdle(f.ctx))
	unassigned, err := f.jobs.Unfinished(f.ctx, "")
	require.NoError(t, err)
	require.Len(t, unassigned, 1)
}

func TestImageRequestedWorkerLacksImage(t *testing.T) {
	f := newFixture(t)
	f.imageWorker(t, "e", "default")
	f.start(t, "1", imageReq("c1", "gpu", map[string]any{"worker": "e"}))
	require.ErrorContains(t, <-f.errs, `worker e has no image "gpu"`)
}

func (f *fixture) poolWorker(t *testing.T, id string, pools ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: id, Repos: []string{"org/api"}, ConcurrencyPools: pools}))
	return c
}

func poolReq(id, pool string, extra map[string]any) core.JobRequest {
	req := agentReq(id, "", extra)
	req.Kind = "shell"
	req.ConcurrencyPool = pool
	return req
}

func TestPoolChoice(t *testing.T) {
	f := newFixture(t)
	plain := f.poolWorker(t, "a-plain")
	gpu := f.poolWorker(t, "b-gpu", "gpu")
	f.start(t, "1", poolReq("c1", "gpu", nil))
	job := recvJob(t, gpu)
	require.Equal(t, "b-gpu", job.Worker)
	require.Equal(t, "gpu", job.ConcurrencyPool)
	for i, pool := range []string{"", "heavy", "light"} {
		f.start(t, fmt.Sprint("p", i), poolReq("d"+fmt.Sprint(i), pool, nil))
		require.Equal(t, "a-plain", recvJob(t, plain).Worker)
	}
}

func TestPoolNoWorkerHasIt(t *testing.T) {
	f := newFixture(t)
	f.poolWorker(t, "e")
	f.start(t, "1", poolReq("c1", "gpu", nil))
	require.ErrorContains(t, <-f.errs, `no worker has concurrency pool "gpu"`)
}

func TestPoolRequestedWorkerLacksPool(t *testing.T) {
	f := newFixture(t)
	f.poolWorker(t, "e")
	f.start(t, "1", poolReq("c1", "gpu", map[string]any{"worker": "e"}))
	require.ErrorContains(t, <-f.errs, `no worker has concurrency pool "gpu"`)
}
