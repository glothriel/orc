package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

const (
	// resultTimeout is the Recv timeout between liveness checks.
	resultTimeout = 10 * time.Minute
	// lostAfter is how long an edge may stay disconnected before its
	// jobs fail with core.ErrAffinityLost.
	lostAfter = 5 * time.Minute
)

// sandboxAffinityKey is the affinity key under which the edge of a sandbox is
// recorded for its owner. Every repository key is `org/repo` and contains a
// `/`, so this key cannot collide with one.
const sandboxAffinityKey = "sandbox"

// DispatcherDeps are the dependencies of the job dispatcher.
type DispatcherDeps struct {
	// Manifests are the central repository manifests (optional): their
	// source is stored in the job's workspace refs.
	Manifests core.CentralManifests
	Registry  *Registry
	Jobs      core.JobStore
	Affinity  core.AffinityStore
	Server    core.EdgeServer
	Clock     core.Clock
	Logger    *slog.Logger
	// HandWritten are the names of the control plane's hand-written proxies
	// (the `proxies` section): an edge must have them to run a job that
	// grants them. Plugin proxy names are not in it.
	HandWritten []string
	// CheckEgress validates the rendered settings of one egress entry
	// (optional); the dispatcher fails the node run with its error.
	CheckEgress func(proxy string, settings map[string]any) error
}

// Dispatcher runs jobs on edges from a workflow (core.JobDispatcher).
type Dispatcher struct {
	d DispatcherDeps
	// ownerMu serialises choosing and recording the edge per sandbox owner,
	// so concurrent first jobs of siblings end on one edge.
	ownerMu sync.Map // owner ID -> *sync.Mutex
}

var _ core.JobDispatcher = (*Dispatcher)(nil)

// NewDispatcher returns a dispatcher.
func NewDispatcher(d DispatcherDeps) *Dispatcher {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Dispatcher{d: d}
}

// Run dispatches the job in a durable step and waits for its result.
func (s *Dispatcher) Run(ctx context.Context, d core.Durable, req core.JobRequest) (core.JobResult, error) {
	var job core.Job
	if err := d.Step(ctx, "dispatch:"+req.ID, func(ctx context.Context) (any, error) {
		return s.dispatch(ctx, req)
	}, &job); err != nil {
		return core.JobResult{}, fmt.Errorf("dispatch %s: %w", req.ID, err)
	}
	for check := 1; ; check++ {
		var res core.JobResult
		ok, err := d.Recv(ctx, JobTopic(req.ID), resultTimeout, &res)
		if errors.Is(err, core.ErrInterrupted) {
			return s.interrupted(ctx, d, req.ID)
		}
		if err != nil {
			return core.JobResult{}, fmt.Errorf("job %s: %w", req.ID, err)
		}
		if ok {
			return res, nil
		}
		var lost bool
		if err := d.Step(ctx, fmt.Sprintf("job:%s/check#%d", req.ID, check), func(ctx context.Context) (any, error) {
			return s.lost(ctx, req.ID)
		}, &lost); err != nil {
			return core.JobResult{}, fmt.Errorf("job %s: %w", req.ID, err)
		}
		if lost {
			return core.JobResult{Status: core.JobError, Error: fmt.Sprintf("job %s: edge disconnected for more than %s: %v", req.ID, lostAfter, core.ErrAffinityLost)}, nil
		}
	}
}

// interrupted cancels a job whose workflow run was interrupted before it
// waited for the result (core.ErrInterrupted), in a durable step, and
// returns the cancellation as its result.
func (s *Dispatcher) interrupted(ctx context.Context, d core.Durable, jobID string) (core.JobResult, error) {
	if err := d.Step(ctx, "job:"+jobID+"/cancel", func(ctx context.Context) (any, error) {
		return nil, s.Cancel(ctx, jobID)
	}, nil); err != nil {
		return core.JobResult{}, fmt.Errorf("job %s: %w", jobID, err)
	}
	return core.JobResult{Status: core.JobError, Error: fmt.Sprintf("job %s: %v", jobID, core.ErrInterrupted)}, nil
}

// Cancel finishes an unfinished job with an error result: the job store
// keeps the first result, so the job is not sent again (Unfinished) and a
// result the edge reports later is ignored. The result is delivered to
// the workflow run, so a Run waiting for it returns. The edge is asked to
// stop the job (CPMessage.Cancel); an edge that is not connected misses
// that and its late result is ignored.
func (s *Dispatcher) Cancel(ctx context.Context, jobID string) error {
	job, err := s.d.Jobs.Get(ctx, jobID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	stored, err := s.d.Jobs.SetResult(ctx, jobID, core.JobResult{Status: core.JobError, Error: "cancelled", Edge: job.Edge})
	if err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	if !stored {
		return nil
	}
	if err := s.d.Registry.deliver(ctx, jobID); err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	if job.Edge == "" {
		return nil
	}
	err = s.d.Server.SendTo(ctx, job.Edge, core.CPMessage{Cancel: jobID})
	if err != nil && !errors.Is(err, core.ErrNotConnected) {
		return fmt.Errorf("cancel job %s on %s: %w", jobID, job.Edge, err)
	}
	return nil
}

func (s *Dispatcher) dispatch(ctx context.Context, req core.JobRequest) (core.Job, error) {
	if job, err := s.d.Jobs.Get(ctx, req.ID); err == nil {
		// re-executed step after a crash: keep the earlier assignment
		return job, s.send(ctx, job)
	} else if !errors.Is(err, core.ErrNotFound) {
		return core.Job{}, fmt.Errorf("load job: %w", err)
	}
	if err := s.fillManifests(ctx, &req); err != nil {
		return core.Job{}, err
	}
	owner := req.SandboxOwner()
	unlock := s.lockOwner(owner)
	defer unlock()
	edge, err := s.pick(ctx, req)
	if err != nil {
		return core.Job{}, err
	}
	job := core.Job{ID: req.ID, WorkflowRunID: req.WorkflowRunID, SandboxRunID: req.SandboxRunID, Kind: req.Kind, Edge: edge, Image: req.Image,
		Workspace: req.Workspace, Params: req.Params, CreatedAt: s.d.Clock.Now()}
	if err := s.d.Jobs.Put(ctx, job); err != nil {
		return core.Job{}, fmt.Errorf("store job: %w", err)
	}
	if edge != "" {
		if err := s.d.Affinity.Put(ctx, owner, sandboxAffinityKey, edge); err != nil {
			return core.Job{}, fmt.Errorf("store sandbox affinity: %w", err)
		}
		for _, key := range affinityKeys(req.Workspace, edge) {
			if err := s.d.Affinity.Put(ctx, req.WorkflowRunID, key, edge); err != nil {
				return core.Job{}, fmt.Errorf("store affinity: %w", err)
			}
		}
	}
	return job, s.send(ctx, job)
}

// lockOwner locks the mutex of a sandbox owner and returns its unlock.
func (s *Dispatcher) lockOwner(owner string) func() {
	v, _ := s.ownerMu.LoadOrStore(owner, &sync.Mutex{})
	mu, ok := v.(*sync.Mutex)
	if !ok {
		return func() {}
	}
	mu.Lock()
	return mu.Unlock
}

// fillManifests sets RepoRef.Manifest of every repository that has a
// central manifest and clears it for the others.
func (s *Dispatcher) fillManifests(ctx context.Context, req *core.JobRequest) error {
	repos := make([]core.RepoRef, len(req.Workspace.Repos))
	copy(repos, req.Workspace.Repos)
	for i := range repos {
		repos[i].Manifest = ""
		if s.d.Manifests == nil {
			continue
		}
		src, found, err := s.d.Manifests.Read(ctx, repos[i].Repo)
		if err != nil {
			return fmt.Errorf("central manifest of %s: %w", repos[i].Repo, err)
		}
		if found {
			repos[i].Manifest = string(src)
		}
	}
	req.Workspace.Repos = repos
	return nil
}

// pick chooses the edge: the edge requested by the job (session
// continuation), the edge of the sandbox of another owner, the (workflow run, repo) affinity of the workspace's
// worktrees on branches, then the least busy edge that has every
// repository.
func (s *Dispatcher) pick(ctx context.Context, req core.JobRequest) (string, error) {
	var params struct {
		Edge   string                    `json:"edge"`
		Agent  string                    `json:"agent"`
		Egress map[string]map[string]any `json:"egress"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return "", fmt.Errorf("job params: %w", err)
		}
	}
	proxies, err := s.checkEgress(params.Egress)
	if err != nil {
		return "", err
	}
	agent := ""
	if req.Kind == "agent" {
		agent = params.Agent
	}
	if params.Edge != "" {
		return params.Edge, s.checkEdge(params.Edge, agent, req.Image, proxies)
	}
	if owner := req.SandboxOwner(); owner != req.WorkflowRunID {
		edge, err := s.d.Affinity.Get(ctx, owner, sandboxAffinityKey)
		if err == nil {
			return edge, s.checkEdge(edge, agent, req.Image, proxies)
		}
		if !errors.Is(err, core.ErrNotFound) {
			return "", fmt.Errorf("load sandbox affinity: %w", err)
		}
	}
	// the worktrees on branches of the workspace must all live on one edge
	found := ""
	for _, r := range req.Workspace.Repos {
		if r.Branch == "" {
			continue
		}
		edge, err := s.d.Affinity.Get(ctx, req.WorkflowRunID, r.Repo)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("load affinity: %w", err)
		}
		if found != "" && edge != found {
			return "", fmt.Errorf("job %s: the worktrees of its workspace are on different edges (%s, %s)", req.ID, found, edge)
		}
		found = edge
	}
	if found != "" {
		return found, s.checkEdge(found, agent, req.Image, proxies)
	}
	edge := s.d.Registry.choose(req.Workspace, agent, req.Image, proxies)
	if edge == "" && s.d.Registry.choose(req.Workspace, agent, req.Image, nil) != "" {
		return "", fmt.Errorf("no edge has the hand-written proxies %s", strings.Join(proxies, ", "))
	}
	if edge == "" && s.d.Registry.choose(req.Workspace, agent, "", proxies) != "" {
		return "", fmt.Errorf("no edge has image %q", req.Image)
	}
	return edge, nil
}

// checkEdge runs checkAgent and checkImage.
func (s *Dispatcher) checkEdge(edge, agent, image string, proxies []string) error {
	if err := s.checkAgent(edge, agent); err != nil {
		return err
	}
	if err := s.checkImage(edge, image); err != nil {
		return err
	}
	if m, known := s.d.Registry.hasProxies(edge, proxies); known && m != "" {
		return fmt.Errorf("edge %s has no proxy %q", edge, m)
	}
	return nil
}

// checkEgress validates the rendered settings of the job's egress entries
// and returns the sorted names of the hand-written proxies among them.
func (s *Dispatcher) checkEgress(egress map[string]map[string]any) ([]string, error) {
	var hand []string
	for name, settings := range egress {
		if s.d.CheckEgress != nil {
			if err := s.d.CheckEgress(name, settings); err != nil {
				return nil, fmt.Errorf("sandbox.egress.%s: %w", name, err)
			}
		}
		if slices.Contains(s.d.HandWritten, name) {
			hand = append(hand, name)
		}
	}
	sort.Strings(hand)
	return hand, nil
}

// checkImage fails when the edge is connected and lacks the image.
func (s *Dispatcher) checkImage(edge, image string) error {
	if has, known := s.d.Registry.hasImage(edge, image); known && !has {
		return fmt.Errorf("edge %s has no image %q", edge, image)
	}
	return nil
}

// checkAgent fails when the edge is connected and lacks the agent; an
// edge that is not connected is not checked (its agents are unknown).
func (s *Dispatcher) checkAgent(edge, agent string) error {
	if agent == "" {
		return nil
	}
	if has, known := s.d.Registry.hasAgent(edge, agent); known && !has {
		return fmt.Errorf("edge %s has no agent %s", edge, agent)
	}
	return nil
}

// send delivers a job to its edge when that edge is connected; otherwise
// the job waits in Unfinished until the edge connects.
func (s *Dispatcher) send(ctx context.Context, job core.Job) error {
	if job.Edge == "" {
		return nil
	}
	err := s.d.Server.SendTo(ctx, job.Edge, core.CPMessage{Job: &job})
	if err != nil && !errors.Is(err, core.ErrNotConnected) {
		return fmt.Errorf("send job: %w", err)
	}
	return nil
}

// lost reports whether the edge of a job has been gone for too long.
func (s *Dispatcher) lost(ctx context.Context, jobID string) (bool, error) {
	job, err := s.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return false, fmt.Errorf("load job: %w", err)
	}
	if job.Edge == "" {
		return false, nil
	}
	return s.d.Registry.disconnectedFor(job.Edge) > lostAfter, nil
}
