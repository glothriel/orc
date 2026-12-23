package worker_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	sysmem "orc/internal/sys/memory"
	"orc/internal/transport/inproc"
	"orc/internal/worker"
)

// fakeCP records worker messages and resends pending jobs on connect.
type fakeCP struct {
	server    func() core.WorkerServer
	mu        sync.Mutex
	pending   []core.Job
	msgs      chan core.WorkerMessage
	connected chan string
	infoMu    sync.Mutex
	info      core.WorkerInfo
}

func (f *fakeCP) Connected(ctx context.Context, info core.WorkerInfo) error {
	f.mu.Lock()
	jobs := append([]core.Job(nil), f.pending...)
	f.mu.Unlock()
	for i := range jobs {
		if err := f.server().SendTo(ctx, info.ID, core.CPMessage{Job: &jobs[i]}); err != nil {
			return err
		}
	}
	f.infoMu.Lock()
	f.info = info
	f.infoMu.Unlock()
	f.connected <- info.ID
	return nil
}

func (f *fakeCP) Message(_ context.Context, workerID string, msg core.WorkerMessage) error {
	if msg.Result != nil {
		msg.Result.Result.Worker = workerID
	}
	if msg.Heartbeat == nil {
		f.msgs <- msg
	}
	return nil
}

func (f *fakeCP) Disconnected(context.Context, string) {}

// next returns the next message of a kind (result, accepted or event).
func (f *fakeCP) next(t *testing.T) core.WorkerMessage {
	t.Helper()
	return <-f.msgs
}

func (f *fakeCP) result(t *testing.T) core.JobMessageResult {
	t.Helper()
	for {
		if m := f.next(t); m.Result != nil {
			return *m.Result
		}
	}
}

// transport builds the CP server and worker clients of one transport.
type transport struct {
	name string
	// newServer returns a server for one Serve call (restartable).
	newServer func(t *testing.T) core.WorkerServer
	newClient func() core.CPClient
}

func inprocTransport() transport {
	hub := inproc.NewHub()
	return transport{name: "inproc", newServer: func(*testing.T) core.WorkerServer { return hub }, newClient: func() core.CPClient { return hub.Client() }}
}

// workerTests are the worker scenarios, run on every transport.
func workerTests() map[string]func(*testing.T, transport) {
	return map[string]func(*testing.T, transport){
		"job runs and reports progress": testJobRunsAndReportsProgress,
		"concurrency pools":             testConcurrencyPools,
		"redelivery during and after":   testRedeliveryDuringAndAfter,
		"worker restart during job":     testWorkerRestartDuringJob,
		"cancel and errors":             testCancelAndErrors,
		"reconnect":                     testReconnect,
		"feedback round trip":           testFeedback,
		"lease and sandbox event":       testLeaseAndSandboxEvent,
	}
}

func TestWorkerInproc(t *testing.T) {
	for name, fn := range workerTests() {
		t.Run(name, func(t *testing.T) { fn(t, inprocTransport()) })
	}
}

type env struct {
	t        *testing.T
	ctx      context.Context //nolint:containedctx // test lifetime
	cp       *fakeCP
	tr       transport
	srvMu    sync.Mutex
	srv      core.WorkerServer
	clock    *sysmem.Clock
	handler  *mocks.MockJobHandler
	ws       *mocks.MockWorkspaces
	handlers *core.Registry[core.JobHandler]
	root     string
	stopHub  context.CancelFunc
}

func newEnv(t *testing.T, tr transport) *env {
	t.Helper()
	ctrl := gomock.NewController(t)
	e := &env{t: t, ctx: context.Background(), tr: tr, clock: sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		handler: mocks.NewMockJobHandler(ctrl), ws: mocks.NewMockWorkspaces(ctrl), handlers: core.NewRegistry[core.JobHandler](), root: t.TempDir()}
	e.cp = &fakeCP{server: e.server, msgs: make(chan core.WorkerMessage, 100), connected: make(chan string, 10)}
	require.NoError(t, e.handlers.Register("shell", e.handler))
	e.serve()
	t.Cleanup(func() { e.stopHub() })
	return e
}

func (e *env) server() core.WorkerServer {
	e.srvMu.Lock()
	defer e.srvMu.Unlock()
	return e.srv
}

func (e *env) serve() {
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	srv := e.tr.newServer(e.t)
	// a server that listens (gRPC) listens before the worker dials: the
	// worker's reconnect backoff runs on the fake clock and would never fire
	if l, ok := srv.(interface {
		Listen(ctx context.Context) (string, error)
	}); ok {
		_, err := l.Listen(ctx)
		require.NoError(e.t, err)
	}
	e.srvMu.Lock()
	e.srv = srv
	e.srvMu.Unlock()
	go func() { _ = srv.Serve(ctx, e.cp); close(done) }()
	e.stopHub = func() { cancel(); <-done }
}

// start runs a worker until the returned stop is called.
func (e *env) start() (stop func()) {
	return e.startPools(map[string]int{"heavy": 2})
}

func (e *env) startPools(pools map[string]int) (stop func()) {
	ed := worker.New(worker.Config{ID: "e1", Repos: []string{"org/api"}, Root: e.root, ConcurrencyPools: pools},
		worker.Deps{Client: e.tr.newClient(), Handlers: e.handlers, Workspaces: e.ws, Clock: e.clock})
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() { _ = ed.Run(ctx); close(done) }()
	require.Equal(e.t, "e1", <-e.cp.connected)
	return func() { cancel(); <-done }
}

func (e *env) send(job core.Job) {
	require.NoError(e.t, e.server().SendTo(e.ctx, "e1", core.CPMessage{Job: &job}))
}

func testJob() core.Job { return core.Job{ID: "i/check/1", WorkflowRunID: "i", Kind: "shell"} }

func testJobRunsAndReportsProgress(t *testing.T, tr transport) {
	e := newEnv(t, tr)
	stop := e.start()
	defer stop()
	release := func() {}
	e.ws.EXPECT().Acquire(gomock.Any(), "i", "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}, gomock.Any()).
		Return(core.WorkspaceDir{Path: "/w"}, func() { release() }, nil)
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), core.WorkspaceDir{Path: "/w"}, gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ core.Job, _ core.WorkspaceDir, sink core.ProgressSink) (core.JobResult, error) {
			require.NoError(t, sink.Emit(ctx, "shell_output", map[string]any{"line": 1}))
			require.NoError(t, sink.Emit(ctx, "shell_output", map[string]any{"line": 2}))
			require.Error(t, sink.Emit(ctx, "bad", func() {}))
			return core.JobResult{Status: core.JobOK, Port: "pass"}, nil
		})
	j := testJob()
	j.Workspace = core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}
	e.send(j)
	require.Equal(t, j.ID, e.cp.next(t).Accepted)
	ev1, ev2 := e.cp.next(t).Event, e.cp.next(t).Event
	require.Equal(t, []int64{1, 2}, []int64{ev1.Seq, ev2.Seq})
	res := e.cp.result(t)
	require.Equal(t, core.JobOK, res.Result.Status)
	require.Equal(t, "e1", res.Result.Worker)
}

// testRedeliveryDuringAndAfter: a job delivered again while it runs is
// ignored; delivered after it finished, it is answered from the cache.
func testRedeliveryDuringAndAfter(t *testing.T, tr transport) {
	job := testJob()
	e := newEnv(t, tr)
	stop := e.start()
	defer stop()
	unblock := make(chan struct{})
	started := make(chan struct{})
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, core.Job, core.WorkspaceDir, core.ProgressSink) (core.JobResult, error) {
			close(started)
			<-unblock
			return core.JobResult{Status: core.JobOK, Port: "pass"}, nil
		}).Times(1)
	e.send(job)
	require.Equal(t, job.ID, e.cp.next(t).Accepted)
	<-started
	e.send(job) // while running
	close(unblock)
	require.Equal(t, core.JobOK, e.cp.result(t).Result.Status)
	e.send(job) // after it finished
	res := e.cp.result(t)
	require.Equal(t, "pass", res.Result.Port)
}

// testWorkerRestartDuringJob: a worker that dies in the middle of a job does
// not cache it; the restarted worker gets the job again on connect and runs
// it from the start.
func testWorkerRestartDuringJob(t *testing.T, tr transport) {
	job := testJob()
	e := newEnv(t, tr)
	e.cp.pending = []core.Job{job}
	started := make(chan struct{}, 2)
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
			started <- struct{}{}
			<-ctx.Done()
			return core.JobResult{}, ctx.Err()
		})
	stop := e.start()
	require.Equal(t, job.ID, e.cp.next(t).Accepted)
	<-started
	stop()
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(core.JobResult{Status: core.JobOK, Port: "pass"}, nil)
	stop = e.start()
	defer stop()
	require.Equal(t, job.ID, e.cp.next(t).Accepted)
	require.Equal(t, core.JobOK, e.cp.result(t).Result.Status)
}

func testCancelAndErrors(t *testing.T, tr transport) {
	job := testJob()
	e := newEnv(t, tr)
	stop := e.start()
	defer stop()
	started := make(chan struct{})
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
			close(started)
			<-ctx.Done()
			return core.JobResult{Status: core.JobOK}, nil
		})
	e.send(job)
	<-started
	require.NoError(t, e.server().SendTo(e.ctx, "e1", core.CPMessage{Cancel: job.ID}))
	res := e.cp.result(t)
	require.Equal(t, core.JobError, res.Result.Status)
	require.Contains(t, res.Result.Error, "context canceled")

	e.send(core.Job{ID: "i/x/1", WorkflowRunID: "i", Kind: "unknown"})
	require.Contains(t, e.cp.result(t).Result.Error, `no handler for job kind "unknown"`)

	e.ws.EXPECT().Acquire(gomock.Any(), "i", "i", gomock.Any(), gomock.Any()).Return(core.WorkspaceDir{}, nil, errors.New("no manifest"))
	e.send(core.Job{ID: "i/y/1", WorkflowRunID: "i", Kind: "shell", Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}}}})
	require.Contains(t, e.cp.result(t).Result.Error, "workspace: no manifest")

	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(core.JobResult{}, errors.New("handler failed"))
	e.send(core.Job{ID: "i/z/1", WorkflowRunID: "i", Kind: "shell"})
	require.Contains(t, e.cp.result(t).Result.Error, "handler failed")
}

// testReconnect: when the CP goes away the worker reconnects with backoff
// and receives the unfinished jobs again.
func testReconnect(t *testing.T, tr transport) {
	job := testJob()
	e := newEnv(t, tr)
	stop := e.start()
	defer stop()
	e.clock.BlockUntil(1) // heartbeat timer
	e.clock.Advance(worker.HeartbeatInterval)
	e.stopHub()
	e.clock.BlockUntil(2) // the next heartbeat and the backoff
	e.cp.pending = []core.Job{job}
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(core.JobResult{Status: core.JobOK, Port: "pass"}, nil)
	e.serve()
	e.clock.Advance(time.Second)
	require.Equal(t, "e1", <-e.cp.connected)
	require.Equal(t, core.JobOK, e.cp.result(t).Result.Status)
}

// testFeedback: SendFeedback waits for the CP's answer to its request;
// an error answer, a duplicate answer and an answer without a request
// are handled.
func testFeedback(t *testing.T, tr transport) {
	e := newEnv(t, tr)
	ed := worker.New(worker.Config{ID: "e1", Repos: []string{"org/api"}, Root: e.root},
		worker.Deps{Client: e.tr.newClient(), Handlers: e.handlers, Workspaces: e.ws, Clock: e.clock})
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() { _ = ed.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	require.Equal(t, "e1", <-e.cp.connected)

	reply := func(msg, errText string) func() error {
		errc := make(chan error, 1)
		go func() {
			m := e.cp.next(t)
			if m.Feedback == nil {
				errc <- errors.New("no feedback message")
				return
			}
			if m.Feedback.JobID != "chat/c/1" || m.Feedback.Text != "add X" {
				errc <- fmt.Errorf("feedback = %+v", *m.Feedback)
				return
			}
			r := core.FeedbackReply{RequestID: m.Feedback.RequestID, Message: msg, Error: errText}
			if err := e.server().SendTo(e.ctx, "e1", core.CPMessage{FeedbackReply: &r}); err != nil {
				errc <- err
				return
			}
			if err := e.server().SendTo(e.ctx, "e1", core.CPMessage{FeedbackReply: &r}); err != nil {
				errc <- fmt.Errorf("a duplicate is dropped: %w", err)
				return
			}
			errc <- nil
		}()
		return func() error { return <-errc }
	}
	require.NoError(t, e.server().SendTo(e.ctx, "e1", core.CPMessage{FeedbackReply: &core.FeedbackReply{RequestID: "unknown"}}))
	wait := reply("sent", "")
	msg, err := ed.SendFeedback(e.ctx, "chat/c/1", "add X")
	require.NoError(t, err)
	require.Equal(t, "sent", msg)
	require.NoError(t, wait())
	wait = reply("", "no wait accepts feedback")
	_, err = ed.SendFeedback(e.ctx, "chat/c/1", "add X")
	require.ErrorContains(t, err, "no wait accepts feedback")
	require.NoError(t, wait())
	cctx, ccancel := context.WithCancel(e.ctx)
	ccancel()
	_, err = ed.SendFeedback(cctx, "chat/c/1", "add X")
	require.Error(t, err)
}

// testLeaseAndSandboxEvent: a job runs under a lease of its workflow run's
// sandbox, ended with the job, and what it waits for is a "sandbox" event.
func testLeaseAndSandboxEvent(t *testing.T, tr transport) {
	e := newEnv(t, tr)
	sbs := mocks.NewMockWorkflowRunSandboxes(gomock.NewController(t))
	ended := make(chan struct{})
	sbs.EXPECT().BeginJob(gomock.Any(), "i", gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _, _ string, _ map[string]string) (context.Context, func()) {
		return ctx, func() { close(ended) }
	})
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
			core.SandboxState(ctx, core.SandboxStateWaiting, "")
			select {
			case <-ended:
				t.Error("lease ended before the job")
			default:
			}
			return core.JobResult{Status: core.JobOK, Port: "pass"}, nil
		})
	ed := worker.New(worker.Config{ID: "e1", Repos: []string{"org/api"}, Root: e.root},
		worker.Deps{Client: e.tr.newClient(), Handlers: e.handlers, Workspaces: e.ws, Sandboxes: sbs, Clock: e.clock})
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() { _ = ed.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	require.Equal(t, "e1", <-e.cp.connected)
	e.send(testJob())
	require.Equal(t, testJob().ID, e.cp.next(t).Accepted)
	ev := e.cp.next(t).Event
	require.Equal(t, "sandbox", ev.Kind)
	require.JSONEq(t, `{"state":"waiting"}`, string(ev.Data))
	require.Equal(t, core.JobOK, e.cp.result(t).Result.Status)
	<-ended
}

// testConcurrencyPools: a full pool blocks only its own jobs, an empty pool
// is heavy, an unknown pool fails the job naming it, and the registration
// lists the sorted pool names.
func testConcurrencyPools(t *testing.T, tr transport) {
	e := newEnv(t, tr)
	stop := e.startPools(map[string]int{"heavy": 1, "gpu": 1})
	defer stop()
	e.cp.infoMu.Lock()
	require.Equal(t, []string{"gpu", "heavy", "light"}, e.cp.info.ConcurrencyPools)
	e.cp.infoMu.Unlock()
	unblock := make(chan struct{})
	started := make(chan string, 8)
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, j core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
			started <- j.ID
			if j.ConcurrencyPool != core.PoolLight {
				<-unblock
			}
			return core.JobResult{Status: core.JobOK, Port: "pass"}, nil
		}).Times(4)
	job := func(id, pool string) core.Job {
		return core.Job{ID: id, WorkflowRunID: id, Kind: "shell", ConcurrencyPool: pool}
	}
	e.send(job("h1", "")) // an empty pool takes a heavy slot
	require.Equal(t, "h1", <-started)
	e.send(job("h2", core.PoolHeavy)) // waits: heavy is full
	e.send(job("l1", core.PoolLight)) // runs
	e.send(job("g1", "gpu"))          // runs: its own pool
	got := map[string]bool{<-started: true, <-started: true}
	require.Equal(t, map[string]bool{"l1": true, "g1": true}, got)
	select {
	case id := <-started:
		t.Fatalf("job %s started while heavy was full", id)
	case <-time.After(100 * time.Millisecond):
	}
	close(unblock)
	require.Equal(t, "h2", <-started)

	e.send(job("u1", "nope"))
	var failed *core.JobResult
	for failed == nil {
		if r := e.cp.result(t); r.JobID == "u1" {
			failed = &r.Result
		}
	}
	require.Equal(t, core.JobError, failed.Status)
	require.Contains(t, failed.Error, `"nope"`)
}
