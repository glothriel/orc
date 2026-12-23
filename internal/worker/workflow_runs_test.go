package worker_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	sysmem "orc/internal/sys/memory"
	"orc/internal/worker"
)

// countingSandboxes makes sandboxes and records their life.
type countingSandboxes struct {
	mu      sync.Mutex
	created []string
	sbs     []*countedSandbox
}

type countedSandbox struct {
	core.GatewaySandbox
	destroyed int
	granted   []core.JobGrant
	revoked   []string
	ran       []core.SandboxExec
}

func (c *countedSandbox) Grant(access core.JobGrant) (core.SandboxGrant, error) {
	c.granted = append(c.granted, access)
	return core.SandboxGrant{Token: "tok", Env: map[string]string{"GRANT": "1", "X": "grant"}}, nil
}

func (c *countedSandbox) Revoke(token string) { c.revoked = append(c.revoked, token) }

// Exec answers like a shell that echoes its last argument and exits 3.
func (c *countedSandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	c.ran = append(c.ran, spec)
	_, _ = io.WriteString(spec.Stdout, spec.Args[len(spec.Args)-1])
	_, _ = io.WriteString(spec.Stderr, "err")
	if spec.Args[0] == "sleep" {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return 3, nil
}

func (c *countedSandbox) Destroy(context.Context) error {
	c.destroyed++
	return nil
}

func (c *countingSandboxes) Attach(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	return nil, core.ErrSandboxGone
}

func (c *countingSandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.created = append(c.created, spec.ID)
	sb := &countedSandbox{}
	c.sbs = append(c.sbs, sb)
	return sb, nil
}

func TestWorkflowRunSandboxes(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{})

	// the workflow run's jobs share one sandbox, also when they start at once
	var wg sync.WaitGroup
	got := make([]core.GatewaySandbox, 8)
	for i := range got {
		wg.Go(func() {
			sb, err := is.Sandbox(ctx, "demo/1")
			require.NoError(t, err)
			got[i] = sb
		})
	}
	wg.Wait()
	for _, sb := range got {
		require.Same(t, got[0], sb)
	}
	other, err := is.Sandbox(ctx, "demo/2")
	require.NoError(t, err)
	require.NotSame(t, got[0], other)
	require.Equal(t, []string{core.WorkflowRunSandboxID("demo/1"), core.WorkflowRunSandboxID("demo/2")}, drv.created)
	require.Regexp(t, `^inst-[0-9a-f]{16}$`, drv.created[0])

	// release destroys it once; the workflow run gets no new one
	require.NoError(t, is.Release(ctx, "demo/1", false))
	require.NoError(t, is.Release(ctx, "demo/1", false))
	require.Equal(t, 1, drv.sbs[0].destroyed)
	require.Zero(t, drv.sbs[1].destroyed)
	_, err = is.Sandbox(ctx, "demo/1")
	require.ErrorIs(t, err, core.ErrReleased)

	// a release before any job
	require.NoError(t, is.Release(ctx, "demo/3", false))
	_, err = is.Sandbox(ctx, "demo/3")
	require.ErrorIs(t, err, core.ErrReleased)
	require.Len(t, drv.created, 2)
}

// TestWorkflowRunExec: the worker's commands run in the workflow run's sandbox
// with a grant of their own, revoked by done.
func TestWorkflowRunExec(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{})
	access := core.JobGrant{Job: "demo/1/push/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "bot/1"}}}
	ex, done, err := is.Exec(ctx, "demo/1", access)
	require.NoError(t, err)
	sb := drv.sbs[0]
	require.Equal(t, []core.JobGrant{access}, sb.granted)

	res, err := ex.Run(ctx, core.ExecSpec{Command: "git", Args: []string{"status"}, Dir: "/w/app", Env: []string{"X=mine"}})
	require.NoError(t, err)
	require.Equal(t, core.ExecResult{ExitCode: 3, Stdout: "status", Stderr: "err"}, res)
	require.Equal(t, []string{"git", "status"}, sb.ran[0].Args)
	require.Equal(t, "/w/app", sb.ran[0].Dir)
	require.Equal(t, map[string]string{"GRANT": "1", "X": "mine"}, sb.ran[0].Env, "the command's environment over the grant's")

	_, err = ex.Run(ctx, core.ExecSpec{Command: "make test", Shell: true})
	require.NoError(t, err)
	require.Equal(t, []string{"bash", "-lc", "make test"}, sb.ran[1].Args)

	res, err = ex.Run(ctx, core.ExecSpec{Command: "sleep", Timeout: 10 * time.Millisecond})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, "sleep", res.Stdout, "the output so far")

	done()
	done()
	require.Equal(t, []string{"tok"}, sb.revoked)

	require.NoError(t, is.Release(ctx, "demo/1", false))
	_, _, err = is.Exec(ctx, "demo/1", access)
	require.ErrorIs(t, err, core.ErrReleased)
}

// sleepySandboxes makes sandboxes that sleep, and keeps some asleep as an
// earlier process would have.
type sleepySandboxes struct {
	mu       sync.Mutex
	kept     map[string]*sleepySandbox
	made     map[string]*sleepySandbox
	attached []string
	created  []string
	plain    bool // make sandboxes that cannot sleep
}

type sleepySandbox struct {
	core.GatewaySandbox
	mu        sync.Mutex
	asleep    bool
	sleeps    int
	wakes     int
	destroyed int
	declines  int // wakes to decline for lack of disk space
}

func (s *sleepySandbox) Sleep(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = true
	s.sleeps++
	return nil
}

func (s *sleepySandbox) Wake(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.declines > 0 {
		s.declines--
		return core.ErrNoDiskSpace
	}
	s.asleep = false
	s.wakes++
	return nil
}

func (s *sleepySandbox) Destroy(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.destroyed++
	return nil
}

func (s *sleepySandbox) state() (asleep bool, sleeps, wakes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asleep, s.sleeps, s.wakes
}

// plainSandbox cannot sleep.
type plainSandbox struct{ core.GatewaySandbox }

func (d *sleepySandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created = append(d.created, spec.ID)
	if d.plain {
		return plainSandbox{}, nil
	}
	sb := &sleepySandbox{}
	if d.made == nil {
		d.made = map[string]*sleepySandbox{}
	}
	d.made[spec.ID] = sb
	return sb, nil
}

func (d *sleepySandboxes) Attach(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	sb, ok := d.kept[spec.ID]
	if !ok {
		return nil, core.ErrSandboxGone
	}
	d.attached = append(d.attached, spec.ID)
	return sb, nil
}

func poolEnv(drv *sleepySandboxes, max int) (*worker.WorkflowRunSandboxes, *sysmem.Clock) {
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{MaxRunning: max, SleepAfter: 5 * time.Minute, Clock: clock}), clock
}

// useAsync takes a lease and a sandbox of the workflow run in the background;
// states reports the states the job went through.
func useAsync(ctx context.Context, p *worker.WorkflowRunSandboxes, run string, states chan<- string) (done chan error, end func()) {
	jctx, end := p.BeginJob(ctx, run, "", nil)
	jctx = core.WithSandboxState(jctx, func(s, _ string) { states <- run + ":" + s })
	done = make(chan error, 1)
	go func() {
		_, err := p.Sandbox(jctx, run)
		done <- err
	}()
	return done, end
}

func waitDone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("job did not get its sandbox")
	}
}

func requirePending(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("job got a sandbox it should wait for")
	case <-time.After(50 * time.Millisecond):
	}
}

// settle waits until n goroutines wait on the clock (grace timers).
func settle(clock *sysmem.Clock, n int) { clock.BlockUntil(n) }

func TestPoolSleepsAfterGraceAndWakes(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{}
	p, clock := poolEnv(drv, 2)
	jctx, end := p.BeginJob(ctx, "a", "", nil)
	_, err := p.Sandbox(jctx, "a")
	require.NoError(t, err)
	sb := drv.made[core.WorkflowRunSandboxID("a")]

	clock.Advance(time.Hour)
	asleep, sleeps, _ := sb.state()
	require.False(t, asleep, "a sandbox with a lease never sleeps")
	require.Zero(t, sleeps)

	end()
	settle(clock, 1)
	clock.Advance(4 * time.Minute)
	asleep, _, _ = sb.state()
	require.False(t, asleep, "not before sleep_after since the last lease ended")
	clock.Advance(time.Minute)
	require.Eventually(t, func() bool { a, _, _ := sb.state(); return a }, 5*time.Second, time.Millisecond)

	states := make(chan string, 4)
	done, end2 := useAsync(ctx, p, "a", states)
	waitDone(t, done)
	defer end2()
	asleep, _, wakes := sb.state()
	require.False(t, asleep)
	require.Equal(t, 1, wakes)
	require.Equal(t, "a:waking", <-states)
	require.Len(t, drv.created, 1, "the same sandbox, not a new one")
}

func TestPoolFullQueuesFIFOWithoutEarlyEviction(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{}
	p, clock := poolEnv(drv, 1)
	states := make(chan string, 8)
	doneA, endA := useAsync(ctx, p, "a", states)
	waitDone(t, doneA)
	doneB, endB := useAsync(ctx, p, "b", states)
	require.Equal(t, "b:waiting", <-states)
	doneC, endC := useAsync(ctx, p, "c", states)
	require.Equal(t, "c:waiting", <-states)
	requirePending(t, doneB)

	// a's job ends: b still waits for the grace period, no early eviction
	endA()
	settle(clock, 1)
	clock.Advance(4 * time.Minute)
	requirePending(t, doneB)
	a := drv.made[core.WorkflowRunSandboxID("a")]
	asleep, _, _ := a.state()
	require.False(t, asleep)

	clock.Advance(time.Minute)
	waitDone(t, doneB) // first in the queue
	requirePending(t, doneC)
	asleep, _, _ = a.state()
	require.True(t, asleep)

	// releasing b's workflow run frees the slot at once
	endB()
	require.NoError(t, p.Release(ctx, "b", false))
	waitDone(t, doneC)
	endC()
}

func TestPoolCancelledJobLeavesQueue(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{}
	p, clock := poolEnv(drv, 1)
	states := make(chan string, 8)
	doneA, endA := useAsync(ctx, p, "a", states)
	waitDone(t, doneA)

	cctx, cancel := context.WithCancel(ctx)
	jctx, endB := p.BeginJob(cctx, "b", "", nil)
	defer endB()
	errB := make(chan error, 1)
	go func() { _, err := p.Sandbox(jctx, "b"); errB <- err }()
	requirePending(t, errB)
	doneC, endC := useAsync(ctx, p, "c", states)
	requirePending(t, doneC)
	cancel()
	require.ErrorIs(t, <-errB, context.Canceled)

	endA()
	settle(clock, 1)
	clock.Advance(5 * time.Minute)
	waitDone(t, doneC)
	endC()
	require.NotContains(t, drv.created, core.WorkflowRunSandboxID("b"), "the cancelled job made no sandbox")
}

func TestPoolReleaseOfWaitingRunEndsItsWait(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{}
	p, _ := poolEnv(drv, 1)
	states := make(chan string, 8)
	doneA, _ := useAsync(ctx, p, "a", states)
	waitDone(t, doneA)
	doneB, _ := useAsync(ctx, p, "b", states)
	requirePending(t, doneB)
	require.NoError(t, p.Release(ctx, "b", false))
	require.ErrorIs(t, <-doneB, core.ErrReleased)
}

func TestPoolAttachesKeptSandboxAndReleasesByID(t *testing.T) {
	ctx := context.Background()
	kept := &sleepySandbox{asleep: true}
	orphan := &sleepySandbox{asleep: true}
	drv := &sleepySandboxes{kept: map[string]*sleepySandbox{
		core.WorkflowRunSandboxID("a"): kept,
		core.WorkflowRunSandboxID("b"): orphan,
	}}
	p, _ := poolEnv(drv, 2)
	states := make(chan string, 4)
	done, end := useAsync(ctx, p, "a", states)
	waitDone(t, done)
	defer end()
	require.Equal(t, "a:waking", <-states)
	asleep, _, wakes := kept.state()
	require.False(t, asleep)
	require.Equal(t, 1, wakes)
	require.Empty(t, drv.created, "attached, not created")

	// b was never opened by this process
	require.NoError(t, p.Release(ctx, "b", false))
	require.Equal(t, 1, orphan.destroyed)
	require.NoError(t, p.Release(ctx, "never-existed", false))
}

func TestPoolDestroyKept(t *testing.T) {
	ctx := context.Background()
	a := &sleepySandbox{asleep: true}
	drv := &sleepySandboxes{kept: map[string]*sleepySandbox{"inst-a": a}}
	p, _ := poolEnv(drv, 2)
	require.NoError(t, p.DestroyKept(ctx, []string{"inst-a", "inst-missing"}))
	require.Equal(t, 1, a.destroyed)
}

func TestPoolIgnoresSandboxesThatCannotSleep(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{plain: true}
	p, clock := poolEnv(drv, 1)
	states := make(chan string, 4)
	for _, run := range []string{"a", "b", "c"} {
		done, end := useAsync(ctx, p, run, states)
		waitDone(t, done)
		defer end()
	}
	clock.Advance(time.Hour)
	require.Empty(t, states, "no waiting, no waking")
	require.Zero(t, clock.Waiters(), "no grace timers")
}

func TestPoolDeclinedWakeRetriesWithReason(t *testing.T) {
	ctx := context.Background()
	drv := &sleepySandboxes{}
	p, clock := poolEnv(drv, 2)
	jctx, end := p.BeginJob(ctx, "a", "", nil)
	_, err := p.Sandbox(jctx, "a")
	require.NoError(t, err)
	sb := drv.made[core.WorkflowRunSandboxID("a")]
	end()
	settle(clock, 1)
	clock.Advance(5 * time.Minute)
	require.Eventually(t, func() bool { a, _, _ := sb.state(); return a }, 5*time.Second, time.Millisecond)
	sb.mu.Lock()
	sb.declines = 2
	sb.mu.Unlock()

	reasons := make(chan string, 4)
	jctx, end = p.BeginJob(ctx, "a", "", nil)
	defer end()
	jctx = core.WithSandboxState(jctx, func(s, reason string) {
		if reason != "" {
			reasons <- s + ":" + reason
		}
	})
	done := make(chan error, 1)
	go func() { _, err := p.Sandbox(jctx, "a"); done <- err }()
	require.Contains(t, <-reasons, "waiting:"+core.ErrNoDiskSpace.Error())
	requirePending(t, done)
	settle(clock, 1)
	clock.Advance(worker.DefaultDiskRetry)
	require.Contains(t, <-reasons, core.ErrNoDiskSpace.Error())
	settle(clock, 1)
	clock.Advance(worker.DefaultDiskRetry)
	waitDone(t, done)
	asleep, _, wakes := sb.state()
	require.False(t, asleep)
	require.Equal(t, 1, wakes)
}

func TestPoolDeclinedWakeIsCancelledWithItsJob(t *testing.T) {
	drv := &sleepySandboxes{}
	p, clock := poolEnv(drv, 2)
	jctx, end := p.BeginJob(context.Background(), "a", "", nil)
	_, err := p.Sandbox(jctx, "a")
	require.NoError(t, err)
	sb := drv.made[core.WorkflowRunSandboxID("a")]
	end()
	settle(clock, 1)
	clock.Advance(5 * time.Minute)
	require.Eventually(t, func() bool { a, _, _ := sb.state(); return a }, 5*time.Second, time.Millisecond)
	sb.mu.Lock()
	sb.declines = 100
	sb.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done, end2 := useAsync(ctx, p, "a", make(chan string, 8))
	defer end2()
	requirePending(t, done)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the declined wake kept waiting after cancel")
	}
}

// TestWithoutCreate: a cleanup never creates a sandbox.
func TestWithoutCreate(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{Clock: sysmem.NewClock(time.Now())})
	_, err := is.Sandbox(core.WithoutCreate(ctx), "demo/1")
	require.ErrorIs(t, err, core.ErrSandboxGone)
	_, _, err = is.Exec(core.WithoutCreate(ctx), "demo/1", core.JobGrant{})
	require.ErrorIs(t, err, core.ErrSandboxGone)
	require.Empty(t, drv.created)

	// an existing sandbox is used
	_, err = is.Sandbox(ctx, "demo/1")
	require.NoError(t, err)
	_, err = is.Sandbox(core.WithoutCreate(ctx), "demo/1")
	require.NoError(t, err)
	require.Len(t, drv.created, 1)

	// a released one is reported as such
	require.NoError(t, is.Release(ctx, "demo/1", false))
	_, err = is.Sandbox(core.WithoutCreate(ctx), "demo/1")
	require.ErrorIs(t, err, core.ErrReleased)
	require.Len(t, drv.created, 1)
}

// TestCancelledJobKeepsSharedSandbox: the job of one workflow run on a shared
// sandbox is cancelled (as a cancel or terminate of the child does); the
// sandbox is not destroyed and a job of a sibling on it still runs.
func TestCancelledJobKeepsSharedSandbox(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{Clock: sysmem.NewClock(time.Now())})

	jobCtx, cancel := context.WithCancel(ctx)
	jobCtx, end := is.BeginJob(jobCtx, "owner", "", nil)
	exec, done, err := is.Exec(jobCtx, "owner", core.JobGrant{})
	require.NoError(t, err)
	errc := make(chan error, 1)
	go func() {
		_, err := exec.Run(jobCtx, core.ExecSpec{Command: "sleep", Args: []string{"60"}})
		errc <- err
	}()
	// a sibling's job on the same sandbox, while the first runs
	sibCtx, sibEnd := is.BeginJob(ctx, "owner", "", nil)
	defer sibEnd()
	sib, sibDone, err := is.Exec(sibCtx, "owner", core.JobGrant{})
	require.NoError(t, err)
	defer sibDone()

	cancel()
	require.ErrorIs(t, <-errc, context.Canceled)
	done()
	end()

	require.Len(t, drv.created, 1)
	require.Zero(t, drv.sbs[0].destroyed)
	res, err := sib.Run(ctx, core.ExecSpec{Command: "echo", Args: []string{"alive"}})
	require.NoError(t, err)
	require.Equal(t, "alive", res.Stdout)
	require.Len(t, drv.created, 1, "no second sandbox")
}
