// Package worker is the worker loop: it connects to the control plane, runs
// jobs with registered handlers in locked workspaces, reports progress and
// caches results so redelivered jobs are answered without running again.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"orc/internal/core"
	"orc/internal/worker/workspace"
)

const (
	// defaultLightJobs is the default size of the light concurrency pool.
	defaultLightJobs = 10
	// HeartbeatInterval is the heartbeat period.
	HeartbeatInterval = 10 * time.Second
	minBackoff        = time.Second
	maxBackoff        = 30 * time.Second
)

// Config identifies the worker.
type Config struct {
	ID      string
	Version string
	Repos   []string
	Agents  []string
	// Root is the state directory (results cache, repos, worktrees).
	Root string
	// ConcurrencyPools are the sizes of the concurrency pools by name; see
	// PoolSizes for the defaults.
	ConcurrencyPools map[string]int
	// Sandboxes are the IDs of the sandboxes the driver kept from an earlier
	// process, sent in the registration.
	Sandboxes []string
	// Proxies are the names of the proxies the worker uses, sent in the
	// registration.
	Proxies []string
	// Images are the image names the worker has, sent in the registration.
	Images []string
	// Tools are the proxies the bundled tools of the worker may call, by tool
	// name, sent in the registration.
	Tools map[string][]string
}

// OrphanSandboxes destroys kept sandboxes by ID.
type OrphanSandboxes interface {
	DestroyKept(ctx context.Context, ids []string) error
}

// Plugins is the set of script plugins of a worker, synced with the control
// plane before every connection.
type Plugins interface {
	// Sync gets the plugin bundles through client and replaces the set.
	Sync(ctx context.Context, client core.CPClient) error
	// Proxies are the names of the proxies the plugins use.
	Proxies() []string
	// ToolProxies are the proxies the tools of the plugins may call, by tool
	// name.
	ToolProxies() map[string][]string
}

// Deps are the worker dependencies.
type Deps struct {
	Client core.CPClient
	// Plugins, when set, is synced before each Connect, and its proxies are
	// added to the ones the worker registers.
	Plugins    Plugins
	Handlers   core.Lookup[core.JobHandler]
	Workspaces core.Workspaces
	// Sandboxes, when set, gets a lease for every job (BeginJob) and its
	// waits reported as "sandbox" progress events.
	Sandboxes core.WorkflowRunSandboxes
	// Orphans, when set, destroys the kept sandboxes the CP names.
	Orphans OrphanSandboxes
	Clock   core.Clock
	Logger  *slog.Logger
}

// Worker runs jobs sent by the control plane.
type Worker struct {
	cfg     Config
	d       Deps
	pools   map[string]chan struct{}
	mu      sync.Mutex
	running map[string]context.CancelFunc
	active  atomic.Int32
	wg      sync.WaitGroup
	// pending feedback requests by request ID
	feedback map[string]chan core.FeedbackReply
	nextReq  atomic.Int64
}

// FeedbackTimeout bounds the wait for the CP's answer to a feedback.
const FeedbackTimeout = 30 * time.Second

// PoolSizes resolves the sizes of the concurrency pools: the configured ones
// with a size above 0, and the defaults for heavy (max(NumCPU/2, 2)) and
// light (10) where they are missing or 0 or less. It is the only place of
// the defaults.
func PoolSizes(configured map[string]int) map[string]int {
	sizes := map[string]int{
		core.PoolHeavy: max(runtime.NumCPU()/2, 2),
		core.PoolLight: defaultLightJobs,
	}
	for name, size := range configured {
		if size > 0 {
			sizes[name] = size
		}
	}
	return sizes
}

// New returns a worker.
func New(cfg Config, d Deps) *Worker {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	pools := map[string]chan struct{}{}
	for name, size := range PoolSizes(cfg.ConcurrencyPools) {
		pools[name] = make(chan struct{}, size)
	}
	return &Worker{cfg: cfg, d: d, pools: pools, running: map[string]context.CancelFunc{},
		feedback: map[string]chan core.FeedbackReply{}}
}

// Run connects and serves until ctx is done, reconnecting with
// exponential backoff (1 s to 30 s). Running jobs are cancelled on return.
func (e *Worker) Run(ctx context.Context) error {
	defer e.wg.Wait()
	defer e.cancelAll()
	var backoff time.Duration
	for {
		connected, err := e.serve(ctx)
		if ctx.Err() != nil {
			_ = e.d.Client.Close()
			return nil
		}
		backoff = nextBackoff(backoff, connected)
		e.d.Logger.Warn("worker connection lost", "worker", e.cfg.ID, "error", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-e.d.Clock.After(backoff):
		}
	}
}

// nextBackoff is the wait before the next connection attempt: 1 s after a
// connection that was established, else double the previous wait, up to
// 30 s.
func nextBackoff(prev time.Duration, connected bool) time.Duration {
	if connected || prev < minBackoff {
		return minBackoff
	}
	return min(prev*2, maxBackoff)
}

// serve runs one connection; connected reports whether Connect succeeded.
func (e *Worker) serve(ctx context.Context) (connected bool, err error) {
	proxies := e.cfg.Proxies
	tools := maps.Clone(e.cfg.Tools)
	if e.d.Plugins != nil {
		// the bundles come in before the worker registers, so no job arrives
		// that needs one that is not there
		if err := e.d.Plugins.Sync(ctx, e.d.Client); err != nil {
			return false, fmt.Errorf("sync plugins: %w", err)
		}
		proxies = slices.Concat(proxies, e.d.Plugins.Proxies())
		if tools == nil {
			tools = map[string][]string{}
		}
		maps.Copy(tools, e.d.Plugins.ToolProxies())
	}
	info := core.WorkerInfo{ID: e.cfg.ID, Version: e.cfg.Version, Repos: e.cfg.Repos, Agents: e.cfg.Agents, ActiveJobs: int(e.active.Load()), Sandboxes: e.cfg.Sandboxes, Proxies: proxies, Images: e.cfg.Images, ConcurrencyPools: slices.Sorted(maps.Keys(e.pools)), Tools: tools}
	if err := e.d.Client.Connect(ctx, info); err != nil {
		return false, fmt.Errorf("connect: %w", err)
	}
	hbCtx, stop := context.WithCancel(ctx)
	defer stop()
	go e.heartbeat(hbCtx)
	for {
		msg, err := e.d.Client.Recv(ctx)
		if err != nil {
			return true, fmt.Errorf("recv: %w", err)
		}
		if msg.Job != nil {
			e.accept(ctx, *msg.Job)
		}
		if msg.Cancel != "" {
			e.cancel(msg.Cancel)
		}
		if len(msg.DestroySandboxes) > 0 && e.d.Orphans != nil {
			if err := e.d.Orphans.DestroyKept(ctx, msg.DestroySandboxes); err != nil {
				e.d.Logger.Warn("destroy orphan sandboxes", "sandboxes", msg.DestroySandboxes, "error", err)
			}
		}
		if msg.FeedbackReply != nil {
			e.answer(*msg.FeedbackReply)
		}
	}
}

// SendFeedback asks the CP to send text to the workflow of the chat job
// jobID and waits for its answer: the message for the agent, or an error
// when nothing was sent.
func (e *Worker) SendFeedback(ctx context.Context, jobID, text string) (string, error) {
	id := fmt.Sprintf("%s/feedback/%d", e.cfg.ID, e.nextReq.Add(1))
	ch := make(chan core.FeedbackReply, 1)
	e.mu.Lock()
	e.feedback[id] = ch
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.feedback, id)
		e.mu.Unlock()
	}()
	if err := e.d.Client.Send(ctx, core.WorkerMessage{Feedback: &core.Feedback{RequestID: id, JobID: jobID, Text: text}}); err != nil {
		return "", fmt.Errorf("send feedback: %w", err)
	}
	select {
	case r := <-ch:
		if r.Error != "" {
			return "", errors.New(r.Error)
		}
		return r.Message, nil
	case <-ctx.Done():
		return "", fmt.Errorf("send feedback: %w", ctx.Err())
	case <-e.d.Clock.After(FeedbackTimeout):
		return "", fmt.Errorf("send feedback: no answer from the control plane within %s", FeedbackTimeout)
	}
}

func (e *Worker) answer(r core.FeedbackReply) {
	e.mu.Lock()
	ch, ok := e.feedback[r.RequestID]
	e.mu.Unlock()
	if !ok {
		e.d.Logger.Debug("feedback reply without a request", "request", r.RequestID)
		return
	}
	select {
	case ch <- r:
	default: // a duplicate answer
	}
}

func (e *Worker) heartbeat(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.d.Clock.After(HeartbeatInterval):
		}
		_ = e.d.Client.Send(ctx, core.WorkerMessage{Heartbeat: &core.Heartbeat{ActiveJobs: int(e.active.Load())}})
	}
}

// accept starts a job unless it is running or already finished.
func (e *Worker) accept(ctx context.Context, job core.Job) {
	e.mu.Lock()
	if _, ok := e.running[job.ID]; ok {
		e.mu.Unlock()
		e.d.Logger.Debug("job already running", "job", job.ID)
		return
	}
	if res, ok := e.cached(job.ID); ok {
		e.mu.Unlock()
		e.report(ctx, job.ID, res)
		return
	}
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.running[job.ID] = cancel
	e.active.Add(1)
	e.wg.Add(1)
	e.mu.Unlock()
	_ = e.d.Client.Send(ctx, core.WorkerMessage{Accepted: job.ID})
	go func() {
		defer e.wg.Done()
		res := e.execute(jobCtx, job)
		e.mu.Lock()
		abandoned := e.running[job.ID] == nil
		delete(e.running, job.ID)
		e.active.Add(-1)
		if !abandoned {
			e.store(job.ID, res)
		}
		e.mu.Unlock()
		cancel()
		if !abandoned {
			e.report(context.WithoutCancel(ctx), job.ID, res)
		}
	}()
}

func (e *Worker) execute(ctx context.Context, job core.Job) core.JobResult {
	pool := job.ConcurrencyPool
	if pool == "" {
		pool = core.PoolHeavy
	}
	sem, ok := e.pools[pool]
	if !ok {
		return errorResult(fmt.Errorf("worker %s has no concurrency pool %q", e.cfg.ID, pool))
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return errorResult(ctx.Err())
	}
	h, ok := e.d.Handlers.Get(job.Kind)
	if !ok {
		return errorResult(fmt.Errorf("no handler for job kind %q", job.Kind))
	}
	snk := &sink{e: e, jobID: job.ID}
	if e.d.Sandboxes != nil {
		var end func()
		if job.SandboxOwner() != job.WorkflowRunID {
			ctx = core.WithSharedSandboxImage(ctx)
		}
		ctx, end = e.d.Sandboxes.BeginJob(ctx, job.SandboxOwner(), job.Image, job.Caches)
		defer end()
		ctx = core.WithCaches(ctx, job.Caches)
		ctx = core.WithSandboxState(ctx, func(state, reason string) {
			ev := map[string]any{"state": state}
			if reason != "" {
				ev["reason"] = reason
			}
			_ = snk.Emit(ctx, "sandbox", ev)
		})
		ctx = core.WithPluginSetupReport(ctx, func(plugin, output string, exitCode int) {
			_ = snk.Emit(ctx, "shell_output", map[string]any{"output": output, "exit_code": exitCode, "plugin": plugin})
		})
	}
	var ws core.WorkspaceDir
	if len(job.Workspace.Repos) > 0 {
		var access map[string]map[string]any
		if src, ok := h.(core.JobAccessSource); ok {
			var err error
			if access, err = src.Access(job); err != nil {
				return errorResult(err)
			}
		}
		dir, release, err := e.d.Workspaces.Acquire(ctx, job.SandboxOwner(), job.WorkflowRunID, job.Workspace, access)
		if err != nil {
			return errorResult(fmt.Errorf("workspace: %w", err))
		}
		defer release()
		ws = dir
	}
	if len(job.Workspace.Repos) == 0 && len(job.Caches) > 0 && e.d.Sandboxes != nil {
		exec, done, err := e.d.Sandboxes.ExecWithoutPluginSetup(ctx, job.SandboxOwner(), core.JobGrant{})
		if err != nil {
			return errorResult(fmt.Errorf("caches: %w", err))
		}
		err = workspace.MountHomeCaches(ctx, exec, job.Caches)
		done()
		if err != nil {
			return errorResult(err)
		}
	}
	res, err := h.Handle(ctx, job, ws, snk)
	if err != nil {
		return errorResult(err)
	}
	if ctx.Err() != nil {
		return errorResult(ctx.Err())
	}
	return res
}

func errorResult(err error) core.JobResult {
	return core.JobResult{Status: core.JobError, Error: err.Error()}
}

// report sends a result; a lost connection is fine because the CP resends
// unfinished jobs on reconnect and the cache answers them.
func (e *Worker) report(ctx context.Context, jobID string, res core.JobResult) {
	res.Worker = e.cfg.ID
	msg := core.WorkerMessage{Result: &core.JobMessageResult{JobID: jobID, Result: res}}
	if err := e.d.Client.Send(ctx, msg); err != nil {
		e.d.Logger.Warn("report result", "job", jobID, "error", err)
	}
}

func (e *Worker) cancel(jobID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.running[jobID]; ok {
		c()
	}
}

// cancelAll stops running jobs without caching their results (the worker
// is going away; the CP will resend them).
func (e *Worker) cancelAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, c := range e.running {
		e.running[id] = nil
		c()
	}
}

func (e *Worker) cachePath(jobID string) string {
	return filepath.Join(e.cfg.Root, "results", strings.ReplaceAll(jobID, "/", "__")+".json")
}

func (e *Worker) cached(jobID string) (core.JobResult, bool) {
	b, err := os.ReadFile(e.cachePath(jobID))
	if err != nil {
		return core.JobResult{}, false
	}
	var res core.JobResult
	if err := json.Unmarshal(b, &res); err != nil {
		return core.JobResult{}, false
	}
	return res, true
}

func (e *Worker) store(jobID string, res core.JobResult) {
	b, err := json.Marshal(res)
	if err == nil {
		path := e.cachePath(jobID)
		if err = os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			err = os.WriteFile(path, b, 0o600)
		}
	}
	if err != nil {
		e.d.Logger.Warn("cache result", "job", jobID, "error", err)
	}
}

// sink sends job progress events with a growing seq.
type sink struct {
	e     *Worker
	jobID string
	seq   atomic.Int64
}

func (s *sink) Emit(ctx context.Context, kind string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("emit %s: %w", kind, err)
	}
	ev := core.JobEvent{JobID: s.jobID, Seq: s.seq.Add(1), Kind: kind, Data: b, At: s.e.d.Clock.Now()}
	if err := s.e.d.Client.Send(ctx, core.WorkerMessage{Event: &ev}); err != nil {
		return fmt.Errorf("emit %s: %w", kind, err)
	}
	return nil
}
