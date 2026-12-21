// Package cp is the control plane: the worker registry, the job dispatcher
// (core.JobDispatcher) and, later, the HTTP API.
package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"orc/internal/core"
)

// MessageSender delivers job results to waiting workflow runs
// (core.WorkflowHost satisfies it).
type MessageSender interface {
	Send(ctx context.Context, workflowRunID, topic string, msg any) error
}

// RegistryDeps are the dependencies of the worker registry.
type RegistryDeps struct {
	Jobs core.JobStore
	// WorkflowRuns, when set, lets the registry tell a worker which of its
	// kept sandboxes to destroy.
	WorkflowRuns core.WorkflowRunReader
	Events       core.JobEventStore
	Results      MessageSender
	Server       core.WorkerServer
	Clock        core.Clock
	Logger       *slog.Logger
	// Chats receives the results of chat turns (jobs chat/...) and the
	// feedback of chat agents; nil: both are dropped.
	Chats ChatHandler
}

// ChatHandler is the chat side of the registry (ChatService).
type ChatHandler interface {
	Result(ctx context.Context, jobID string, res core.JobResult) error
	Feedback(ctx context.Context, fb core.Feedback) core.FeedbackReply
	WorkerDisconnected(ctx context.Context, workerID string)
}

type workerState struct {
	info           core.WorkerInfo
	connected      bool
	disconnectedAt time.Time
}

// Registry tracks workers and handles their messages (core.WorkerHandler).
type Registry struct {
	d       RegistryDeps
	mu      sync.Mutex
	workers map[string]*workerState
	// proxies are the CP's proxy names; nil until SetProxies: no check.
	proxies map[string]bool
}

// SetProxies sets the names of the CP's proxies: a worker naming another
// one in WorkerInfo.Proxies is rejected when it connects.
func (r *Registry) SetProxies(names []string) {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	r.mu.Lock()
	r.proxies = m
	r.mu.Unlock()
}

// checkProxies returns an error naming the first proxy of the worker the CP
// has not.
func (r *Registry) checkProxies(info core.WorkerInfo) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proxies == nil {
		return nil
	}
	for _, n := range info.Proxies {
		if !r.proxies[n] {
			return fmt.Errorf("worker %s: proxy %q is not configured on the control plane", info.ID, n)
		}
	}
	return nil
}

var _ core.WorkerHandler = (*Registry)(nil)

// NewRegistry returns an empty registry.
func NewRegistry(d RegistryDeps) *Registry {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Registry{d: d, workers: map[string]*workerState{}}
}

// Connected records the worker and sends it every unfinished job: its own
// and unassigned jobs for its repositories.
func (r *Registry) Connected(ctx context.Context, info core.WorkerInfo) error {
	if err := r.checkProxies(info); err != nil {
		return err
	}
	now := r.d.Clock.Now()
	info.Connected, info.LastSeen = true, now
	r.mu.Lock()
	r.workers[info.ID] = &workerState{info: info, connected: true}
	r.mu.Unlock()
	r.d.Logger.Info("worker connected", "worker", info.ID, "repos", info.Repos)

	jobs, err := r.d.Jobs.Unfinished(ctx, info.ID)
	if err != nil {
		return fmt.Errorf("unfinished jobs: %w", err)
	}
	unassigned, err := r.d.Jobs.Unfinished(ctx, "")
	if err != nil {
		return fmt.Errorf("unassigned jobs: %w", err)
	}
	for _, job := range unassigned {
		if !serves(info, job.Workspace) || !workerHasAgent(info, jobAgent(job.Kind, job.Params)) || !workerHasPool(info, job.ConcurrencyPool) {
			continue
		}
		job.Worker = info.ID
		if err := r.d.Jobs.Put(ctx, job); err != nil {
			return fmt.Errorf("assign job %s: %w", job.ID, err)
		}
		jobs = append(jobs, job)
	}
	for i := range jobs {
		if err := r.d.Server.SendTo(ctx, info.ID, core.CPMessage{Job: &jobs[i]}); err != nil {
			return fmt.Errorf("resend job %s: %w", jobs[i].ID, err)
		}
	}
	r.destroyOrphans(ctx, info)
	return nil
}

// destroyOrphans tells the worker to destroy the sandboxes it kept whose
// workflow run is not running (ended, or unknown to the CP). A workflow run
// that waits for an event is running, so its sandbox stays.
func (r *Registry) destroyOrphans(ctx context.Context, info core.WorkerInfo) {
	if len(info.Sandboxes) == 0 || r.d.WorkflowRuns == nil {
		return
	}
	runs, err := r.d.WorkflowRuns.List(ctx, core.WorkflowRunFilter{Status: core.WorkflowRunRunning})
	if err != nil {
		// keep everything: a sandbox is destroyed only on evidence
		r.d.Logger.Warn("list running workflow runs for orphan sandboxes", "worker", info.ID, "error", err)
		return
	}
	alive := make(map[string]bool, len(runs))
	for _, run := range runs {
		alive[core.WorkflowRunSandboxID(run.SandboxOwner())] = true
	}
	var orphans []string
	for _, id := range info.Sandboxes {
		if !alive[id] {
			orphans = append(orphans, id)
		}
	}
	if len(orphans) == 0 {
		return
	}
	if err := r.d.Server.SendTo(ctx, info.ID, core.CPMessage{DestroySandboxes: orphans}); err != nil {
		r.d.Logger.Warn("send orphan sandboxes", "worker", info.ID, "error", err)
		return
	}
	r.d.Logger.Info("orphan sandboxes of a worker", "worker", info.ID, "sandboxes", orphans)
}

// Message handles a message from a worker.
func (r *Registry) Message(ctx context.Context, workerID string, msg core.WorkerMessage) error {
	r.touch(workerID, msg.Heartbeat)
	if msg.Event != nil {
		if err := r.d.Events.Append(ctx, *msg.Event); err != nil && !errors.Is(err, core.ErrAlreadyExists) {
			return fmt.Errorf("job event: %w", err)
		}
	}
	if fb := msg.Feedback; fb != nil {
		reply := core.FeedbackReply{RequestID: fb.RequestID, Error: "this control plane has no chats"}
		if h := r.chats(); h != nil {
			reply = h.Feedback(ctx, *fb)
		}
		if err := r.d.Server.SendTo(ctx, workerID, core.CPMessage{FeedbackReply: &reply}); err != nil {
			r.d.Logger.Warn("feedback reply", "worker", workerID, "error", err)
		}
	}
	if res := msg.Result; res != nil {
		res.Result.Worker = workerID
		if _, _, ok := core.ChatOfJob(res.JobID); ok {
			// chat turns are not workflow jobs: no job store, no workflow run
			h := r.chats()
			if h == nil {
				return nil
			}
			if err := h.Result(ctx, res.JobID, res.Result); err != nil {
				return fmt.Errorf("chat result: %w", err)
			}
			return nil
		}
		if _, err := r.d.Jobs.SetResult(ctx, res.JobID, res.Result); err != nil {
			if errors.Is(err, core.ErrNotFound) {
				// fire-and-forget jobs (workspace.release) are not stored
				r.d.Logger.Debug("result of an untracked job dropped", "worker", workerID, "job", res.JobID, "status", res.Result.Status)
				return nil
			}
			return fmt.Errorf("job result: %w", err)
		}
		if err := r.deliver(ctx, res.JobID); err != nil {
			return err
		}
	}
	if msg.Accepted != "" {
		r.d.Logger.Debug("job accepted", "worker", workerID, "job", msg.Accepted)
	}
	return nil
}

func (r *Registry) touch(workerID string, hb *core.Heartbeat) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok {
		return
	}
	st.info.LastSeen = r.d.Clock.Now()
	if hb != nil {
		st.info.ActiveJobs = hb.ActiveJobs
	}
}

// Disconnected marks the worker as disconnected; its running chat turns
// fail.
func (r *Registry) Disconnected(ctx context.Context, workerID string) {
	r.mu.Lock()
	if st, ok := r.workers[workerID]; ok {
		st.connected, st.info.Connected = false, false
		st.disconnectedAt = r.d.Clock.Now()
	}
	chats := r.d.Chats
	r.mu.Unlock()
	r.d.Logger.Info("worker disconnected", "worker", workerID)
	if chats != nil {
		chats.WorkerDisconnected(ctx, workerID)
	}
}

// SetChats sets the chat handler (the chat service needs the registry, so
// it is set after both exist).
func (r *Registry) SetChats(h ChatHandler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.d.Chats = h
}

func (r *Registry) chats() ChatHandler {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.d.Chats
}

// IsConnected reports whether a worker is connected now.
func (r *Registry) IsConnected(workerID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	return ok && st.connected
}

// WorkerToolProxies returns the proxies a tool of the worker may call, as it
// reported them in its registration.
func (r *Registry) WorkerToolProxies(workerID, tool string) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok {
		return nil, false
	}
	proxies, ok := st.info.Tools[tool]
	return proxies, ok
}

// Workers returns the known workers ordered by ID.
func (r *Registry) Workers() []core.WorkerInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]core.WorkerInfo, 0, len(r.workers))
	for _, st := range r.workers {
		out = append(out, st.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// anyAgent is the need of an agent job that names no agent: the worker starts
// its default agent, so it must have one.
const anyAgent = "*"

// jobAgent is the agent a job needs: params.agent of kind agent, anyAgent when
// it names none; "" for other kinds or with unreadable params.
func jobAgent(kind string, params json.RawMessage) string {
	if kind != "agent" {
		return ""
	}
	if len(params) == 0 {
		return anyAgent
	}
	var p struct {
		Agent string `json:"agent"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	if p.Agent == "" {
		return anyAgent
	}
	return p.Agent
}

// workerHasAgent reports whether a worker has the agent ("" is always had,
// anyAgent by a worker with at least one agent).
func workerHasAgent(info core.WorkerInfo, agent string) bool {
	return agent == "" || agent == anyAgent && len(info.Agents) > 0 || slices.Contains(info.Agents, agent)
}

// workerHasImage reports whether a worker has the image: "" and the default
// image are always had, and a worker registering no images (host driver)
// accepts every image.
func workerHasImage(info core.WorkerInfo, image string) bool {
	return image == "" || image == core.DefaultImage || len(info.Images) == 0 || slices.Contains(info.Images, image)
}

// workerHasPool reports whether a worker has the concurrency pool: "" is
// always had, and every worker has heavy and light.
func workerHasPool(info core.WorkerInfo, pool string) bool {
	return pool == "" || pool == core.PoolHeavy || pool == core.PoolLight || slices.Contains(info.ConcurrencyPools, pool)
}

// hasPool reports whether the worker is connected and whether it has the
// concurrency pool. Workers that are not connected are unknown: known is false.
func (r *Registry) hasPool(workerID, pool string) (has, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok || !st.connected {
		return false, false
	}
	return workerHasPool(st.info, pool), true
}

// hasImage reports whether the worker is connected and whether it has the
// image. Workers that are not connected are unknown: known is false.
func (r *Registry) hasImage(workerID, image string) (has, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok || !st.connected {
		return false, false
	}
	return workerHasImage(st.info, image), true
}

// hasAgent reports whether the worker is connected and whether it has the
// agent. Workers that are not connected are unknown: known is false.
func (r *Registry) hasAgent(workerID, agent string) (has, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok || !st.connected {
		return false, false
	}
	return workerHasAgent(st.info, agent), true
}

// hasProxies reports whether the worker is connected and has every proxy of
// names. A worker that is not connected, or sent no proxy info, is unknown:
// known is false. missing is the first name the worker lacks.
func (r *Registry) hasProxies(workerID string, names []string) (missing string, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok || !st.connected {
		return "", false
	}
	m, known := missingProxy(st.info, names)
	return m, known
}

// missingProxy returns the first of names the worker does not list; known is
// false when the worker sent no proxy info.
func missingProxy(info core.WorkerInfo, names []string) (string, bool) {
	if len(info.Proxies) == 0 {
		return "", false
	}
	for _, n := range names {
		if !slices.Contains(info.Proxies, n) {
			return n, true
		}
	}
	return "", true
}

// choose picks a connected worker serving the workspace and having the
// agent, the image ("": any), the concurrency pool and the hand-written proxies with the fewest
// active jobs (ties: first by ID), or "" when none is connected.
func (r *Registry) choose(ws core.WorkspaceRef, agent, image, pool string, proxies []string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	best := ""
	bestActive := 0
	ids := make([]string, 0, len(r.workers))
	for id := range r.workers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := r.workers[id]
		if !st.connected || !serves(st.info, ws) || !workerHasAgent(st.info, agent) || !workerHasImage(st.info, image) || !workerHasPool(st.info, pool) {
			continue
		}
		if m, _ := missingProxy(st.info, proxies); m != "" {
			continue
		}
		if best == "" || st.info.ActiveJobs < bestActive {
			best, bestActive = id, st.info.ActiveJobs
		}
	}
	return best
}

// disconnectedFor returns how long a worker has been disconnected (zero
// when connected; unknown workers count as disconnected since forever).
func (r *Registry) disconnectedFor(workerID string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.workers[workerID]
	if !ok {
		return time.Duration(1<<63 - 1)
	}
	if st.connected {
		return 0
	}
	return r.d.Clock.Now().Sub(st.disconnectedAt)
}

// serves reports whether a worker has every repository of a workspace
// (worker repositories may be org/* patterns).
func serves(info core.WorkerInfo, ws core.WorkspaceRef) bool {
	for _, repo := range ws.RepoNames() {
		if !core.MatchAnyRepo(info.Repos, repo) {
			return false
		}
	}
	return true
}

// affinityKeys are the affinity records of a job on worker: the repository
// for a worktree on a branch (shared by every job of the workflow run in that
// repository, it decides the worker of later jobs), repo@base@worker for a
// read-only checkout of the base (only so that the release reaches every
// worker holding one; any worker can make another).
func affinityKeys(ws core.WorkspaceRef, worker string) []string {
	var keys []string
	for _, r := range ws.Repos {
		if r.Branch != "" {
			keys = append(keys, r.Repo)
		} else {
			keys = append(keys, r.Repo+"@base@"+worker)
		}
	}
	return keys
}

// JobTopic is the topic on which a workflow run receives the result of a job.
func JobTopic(jobID string) string { return "job:" + jobID }

// deliver sends the stored result of a job to its workflow run: the first
// stored result is the one delivered, also on duplicates.
func (r *Registry) deliver(ctx context.Context, jobID string) error {
	job, err := r.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return fmt.Errorf("job result: %w", err)
	}
	if err := r.d.Results.Send(ctx, job.WorkflowRunID, JobTopic(job.ID), *job.Result); err != nil {
		if errors.Is(err, core.ErrNotFound) {
			// the workflow run does not exist (any more): drop, do not retry
			r.d.Logger.Warn("job result for an unknown workflow run dropped", "workflow_run", job.WorkflowRunID, "job", job.ID)
			return nil
		}
		return fmt.Errorf("deliver job result: %w", err)
	}
	return nil
}
