// Package cp is the control plane: the edge registry, the job dispatcher
// (core.JobRunner) and, later, the HTTP API.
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

// RegistryDeps are the dependencies of the edge registry.
type RegistryDeps struct {
	Jobs    core.JobStore
	Events  core.JobEventStore
	Results MessageSender
	Server  core.EdgeServer
	Clock   core.Clock
	Logger  *slog.Logger
	// Chats receives the results of chat turns (jobs chat/...) and the
	// feedback of chat agents; nil: both are dropped.
	Chats ChatHandler
}

// ChatHandler is the chat side of the registry (ChatService).
type ChatHandler interface {
	Result(ctx context.Context, jobID string, res core.JobResult) error
	Feedback(ctx context.Context, fb core.Feedback) core.FeedbackReply
	EdgeDisconnected(ctx context.Context, edgeID string)
}

type edgeState struct {
	info           core.EdgeInfo
	connected      bool
	disconnectedAt time.Time
}

// Registry tracks edges and handles their messages (core.EdgeHandler).
type Registry struct {
	d     RegistryDeps
	mu    sync.Mutex
	edges map[string]*edgeState
}

var _ core.EdgeHandler = (*Registry)(nil)

// NewRegistry returns an empty registry.
func NewRegistry(d RegistryDeps) *Registry {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Registry{d: d, edges: map[string]*edgeState{}}
}

// Connected records the edge and sends it every unfinished job: its own
// and unassigned jobs for its repositories.
func (r *Registry) Connected(ctx context.Context, info core.EdgeInfo) error {
	now := r.d.Clock.Now()
	info.Connected, info.LastSeen = true, now
	r.mu.Lock()
	r.edges[info.ID] = &edgeState{info: info, connected: true}
	r.mu.Unlock()
	r.d.Logger.Info("edge connected", "edge", info.ID, "repos", info.Repos)

	jobs, err := r.d.Jobs.Unfinished(ctx, info.ID)
	if err != nil {
		return fmt.Errorf("unfinished jobs: %w", err)
	}
	unassigned, err := r.d.Jobs.Unfinished(ctx, "")
	if err != nil {
		return fmt.Errorf("unassigned jobs: %w", err)
	}
	for _, job := range unassigned {
		if !serves(info, job.Workspace) || !edgeRunners(info, jobRunner(job.Kind, job.Params)) {
			continue
		}
		job.Edge = info.ID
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
	return nil
}

// Message handles a message from an edge.
func (r *Registry) Message(ctx context.Context, edgeID string, msg core.EdgeMessage) error {
	r.touch(edgeID, msg.Heartbeat)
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
		if err := r.d.Server.SendTo(ctx, edgeID, core.CPMessage{FeedbackReply: &reply}); err != nil {
			r.d.Logger.Warn("feedback reply", "edge", edgeID, "error", err)
		}
	}
	if res := msg.Result; res != nil {
		res.Result.Edge = edgeID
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
				r.d.Logger.Debug("result of an untracked job dropped", "edge", edgeID, "job", res.JobID, "status", res.Result.Status)
				return nil
			}
			return fmt.Errorf("job result: %w", err)
		}
		if err := r.deliver(ctx, res.JobID); err != nil {
			return err
		}
	}
	if msg.Accepted != "" {
		r.d.Logger.Debug("job accepted", "edge", edgeID, "job", msg.Accepted)
	}
	return nil
}

func (r *Registry) touch(edgeID string, hb *core.Heartbeat) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.edges[edgeID]
	if !ok {
		return
	}
	st.info.LastSeen = r.d.Clock.Now()
	if hb != nil {
		st.info.ActiveJobs = hb.ActiveJobs
	}
}

// Disconnected marks the edge as disconnected; its running chat turns
// fail.
func (r *Registry) Disconnected(ctx context.Context, edgeID string) {
	r.mu.Lock()
	if st, ok := r.edges[edgeID]; ok {
		st.connected, st.info.Connected = false, false
		st.disconnectedAt = r.d.Clock.Now()
	}
	chats := r.d.Chats
	r.mu.Unlock()
	r.d.Logger.Info("edge disconnected", "edge", edgeID)
	if chats != nil {
		chats.EdgeDisconnected(ctx, edgeID)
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

// IsConnected reports whether an edge is connected now.
func (r *Registry) IsConnected(edgeID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.edges[edgeID]
	return ok && st.connected
}

// Edges returns the known edges ordered by ID.
func (r *Registry) Edges() []core.EdgeInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]core.EdgeInfo, 0, len(r.edges))
	for _, st := range r.edges {
		out = append(out, st.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// jobRunner is the runner an agent job needs: params.runner of kind agent;
// "" for other kinds, without a runner or with unreadable params.
func jobRunner(kind string, params json.RawMessage) string {
	if kind != "agent" || len(params) == 0 {
		return ""
	}
	var p struct {
		Runner string `json:"runner"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	return p.Runner
}

// edgeRunners reports whether an edge has the runner ("" is always had).
func edgeRunners(info core.EdgeInfo, runner string) bool {
	return runner == "" || slices.Contains(info.Runners, runner)
}

// hasRunner reports whether the edge is connected and whether it has the
// runner. Edges that are not connected are unknown: known is false.
func (r *Registry) hasRunner(edgeID, runner string) (has, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.edges[edgeID]
	if !ok || !st.connected {
		return false, false
	}
	return edgeRunners(st.info, runner), true
}

// choose picks a connected edge serving the workspace and having the
// runner ("": any) with the fewest active jobs (ties: first by ID), or ""
// when none is connected.
func (r *Registry) choose(ws core.WorkspaceRef, runner string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	best := ""
	bestActive := 0
	ids := make([]string, 0, len(r.edges))
	for id := range r.edges {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := r.edges[id]
		if !st.connected || !serves(st.info, ws) || !edgeRunners(st.info, runner) {
			continue
		}
		if best == "" || st.info.ActiveJobs < bestActive {
			best, bestActive = id, st.info.ActiveJobs
		}
	}
	return best
}

// disconnectedFor returns how long an edge has been disconnected (zero
// when connected; unknown edges count as disconnected since forever).
func (r *Registry) disconnectedFor(edgeID string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.edges[edgeID]
	if !ok {
		return time.Duration(1<<63 - 1)
	}
	if st.connected {
		return 0
	}
	return r.d.Clock.Now().Sub(st.disconnectedAt)
}

// serves reports whether an edge has every repository of a workspace
// (edge repositories may be org/* patterns).
func serves(info core.EdgeInfo, ws core.WorkspaceRef) bool {
	for _, repo := range ws.RepoNames() {
		if !core.MatchAnyRepo(info.Repos, repo) {
			return false
		}
	}
	return true
}

// affinityKeys are the affinity records of a job on edge: the repository
// for a worktree on a branch (shared by every job of the workflow run in that
// repository, it decides the edge of later jobs), repo@base@edge for a
// read-only checkout of the base (only so that the release reaches every
// edge holding one; any edge can make another).
func affinityKeys(ws core.WorkspaceRef, edge string) []string {
	var keys []string
	for _, r := range ws.Repos {
		if r.Branch != "" {
			keys = append(keys, r.Repo)
		} else {
			keys = append(keys, r.Repo+"@base@"+edge)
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
