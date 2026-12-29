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
	// lostAfter is how long a worker may stay disconnected before its
	// jobs fail with core.ErrAffinityLost.
	lostAfter = 5 * time.Minute
)

// sandboxAffinityKey is the affinity key under which the worker of a sandbox is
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
	Server    core.WorkerServer
	Clock     core.Clock
	Logger    *slog.Logger
	// HandWritten are the names of the control plane's hand-written proxies
	// (the `proxies` section): a worker must have them to run a job that
	// grants them. Plugin proxy names are not in it.
	HandWritten []string
	// CheckAccess validates the rendered settings of one access entry
	// (optional); the dispatcher fails the node run with its error.
	CheckAccess func(proxy string, settings map[string]any) error
	// Skills is the control plane's skill pool (optional): agent jobs carry
	// its selection and the files of the skills it has.
	Skills core.SkillCatalog
}

// Dispatcher runs jobs on workers from a workflow (core.JobDispatcher).
type Dispatcher struct {
	d DispatcherDeps
	// ownerMu serialises choosing and recording the worker per sandbox owner,
	// so concurrent first jobs of siblings end on one worker.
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

// Run dispatches the job in a durable step and waits for its result. A
// result already stored for the job (orc.db finished it, dbos.db lost the
// message) is redelivered before the first Recv, outside any step, so the
// recorded steps stay as they were and the run does not wait for it.
func (s *Dispatcher) Run(ctx context.Context, d core.Durable, req core.JobRequest) (core.JobResult, error) {
	var job core.Job
	if err := d.Step(ctx, "dispatch:"+req.ID, func(ctx context.Context) (any, error) {
		return s.dispatch(ctx, req)
	}, &job); err != nil {
		return core.JobResult{}, fmt.Errorf("dispatch %s: %w", req.ID, err)
	}
	if err := s.redeliver(ctx, req.ID); err != nil {
		return core.JobResult{}, fmt.Errorf("job %s: %w", req.ID, err)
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
			return core.JobResult{Status: core.JobError, Error: fmt.Sprintf("job %s: worker disconnected for more than %s: %v", req.ID, lostAfter, core.ErrAffinityLost)}, nil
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
// result the worker reports later is ignored. The result is delivered to
// the workflow run, so a Run waiting for it returns. The worker is asked to
// stop the job (CPMessage.Cancel); a worker that is not connected misses
// that and its late result is ignored.
func (s *Dispatcher) Cancel(ctx context.Context, jobID string) error {
	job, err := s.d.Jobs.Get(ctx, jobID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	stored, err := s.d.Jobs.SetResult(ctx, jobID, core.JobResult{Status: core.JobError, Error: "cancelled", Worker: job.Worker})
	if err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	if !stored {
		return nil
	}
	if err := s.d.Registry.deliver(ctx, jobID); err != nil {
		return fmt.Errorf("cancel job %s: %w", jobID, err)
	}
	if job.Worker == "" {
		return nil
	}
	err = s.d.Server.SendTo(ctx, job.Worker, core.CPMessage{Cancel: jobID})
	if err != nil && !errors.Is(err, core.ErrNotConnected) {
		return fmt.Errorf("cancel job %s on %s: %w", jobID, job.Worker, err)
	}
	return nil
}

func (s *Dispatcher) dispatch(ctx context.Context, req core.JobRequest) (core.Job, error) {
	if job, err := s.d.Jobs.Get(ctx, req.ID); err == nil {
		// re-executed step after a crash: keep the earlier assignment; a
		// finished job is not sent again
		if job.Result != nil {
			return job, nil
		}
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
	worker, err := s.pick(ctx, req)
	if err != nil {
		return core.Job{}, err
	}
	job := core.Job{ID: req.ID, WorkflowRunID: req.WorkflowRunID, SandboxRunID: req.SandboxRunID, Kind: req.Kind, Worker: worker, Image: req.Image, ConcurrencyPool: req.ConcurrencyPool,
		Workspace: req.Workspace, Params: req.Params, Caches: req.Caches, CreatedAt: s.d.Clock.Now()}
	if req.Kind == "agent" && s.d.Skills != nil {
		job.SkillNames, job.Skills = s.d.Skills.Select(req.Skills)
	}
	if err := s.d.Jobs.Put(ctx, job); err != nil {
		return core.Job{}, fmt.Errorf("store job: %w", err)
	}
	if worker != "" {
		if err := s.d.Affinity.Put(ctx, owner, sandboxAffinityKey, worker); err != nil {
			return core.Job{}, fmt.Errorf("store sandbox affinity: %w", err)
		}
		for _, key := range affinityKeys(req.Workspace, worker) {
			if err := s.d.Affinity.Put(ctx, req.WorkflowRunID, key, worker); err != nil {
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

// pick chooses the worker: the worker requested by the job (session
// continuation), the worker of the sandbox of another owner, the (workflow run, repo) affinity of the workspace's
// worktrees on branches, then the least busy worker that has every
// repository.
func (s *Dispatcher) pick(ctx context.Context, req core.JobRequest) (string, error) {
	var params struct {
		Worker string                    `json:"worker"`
		Access map[string]map[string]any `json:"access"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return "", fmt.Errorf("job params: %w", err)
		}
	}
	proxies, err := s.checkAccess(params.Access)
	if err != nil {
		return "", err
	}
	agent := jobAgent(req.Kind, req.Params)
	if params.Worker != "" {
		return params.Worker, s.checkWorker(params.Worker, agent, req.Image, req.ConcurrencyPool, proxies)
	}
	if owner := req.SandboxOwner(); owner != req.WorkflowRunID {
		worker, err := s.d.Affinity.Get(ctx, owner, sandboxAffinityKey)
		if err == nil {
			return worker, s.checkWorker(worker, agent, req.Image, req.ConcurrencyPool, proxies)
		}
		if !errors.Is(err, core.ErrNotFound) {
			return "", fmt.Errorf("load sandbox affinity: %w", err)
		}
	}
	// the worktrees on branches of the workspace must all live on one worker
	found := ""
	for _, r := range req.Workspace.Repos {
		if r.Branch == "" {
			continue
		}
		worker, err := s.d.Affinity.Get(ctx, req.WorkflowRunID, r.Repo)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("load affinity: %w", err)
		}
		if found != "" && worker != found {
			return "", fmt.Errorf("job %s: the worktrees of its workspace are on different workers (%s, %s)", req.ID, found, worker)
		}
		found = worker
	}
	if found != "" {
		return found, s.checkWorker(found, agent, req.Image, req.ConcurrencyPool, proxies)
	}
	worker := s.d.Registry.choose(req.Workspace, agent, req.Image, req.ConcurrencyPool, proxies)
	if worker == "" && s.d.Registry.choose(req.Workspace, agent, req.Image, req.ConcurrencyPool, nil) != "" {
		return "", fmt.Errorf("no worker has the hand-written proxies %s", strings.Join(proxies, ", "))
	}
	if worker == "" && s.d.Registry.choose(req.Workspace, agent, "", req.ConcurrencyPool, proxies) != "" {
		return "", fmt.Errorf("no worker has image %q", req.Image)
	}
	if worker == "" && s.d.Registry.choose(req.Workspace, agent, req.Image, "", proxies) != "" {
		return "", fmt.Errorf("no worker has concurrency pool %q", req.ConcurrencyPool)
	}
	return worker, nil
}

// checkWorker runs checkAgent, checkImage and checkPool.
func (s *Dispatcher) checkWorker(worker, agent, image, pool string, proxies []string) error {
	if err := s.checkAgent(worker, agent); err != nil {
		return err
	}
	if err := s.checkImage(worker, image); err != nil {
		return err
	}
	if err := s.checkPool(worker, pool); err != nil {
		return err
	}
	if m, known := s.d.Registry.hasProxies(worker, proxies); known && m != "" {
		return fmt.Errorf("worker %s has no proxy %q", worker, m)
	}
	return nil
}

// checkAccess validates the rendered settings of the job's access entries
// and returns the sorted names of the hand-written proxies among them.
func (s *Dispatcher) checkAccess(access map[string]map[string]any) ([]string, error) {
	var hand []string
	for name, settings := range access {
		if s.d.CheckAccess != nil {
			if err := s.d.CheckAccess(name, settings); err != nil {
				return nil, fmt.Errorf("sandbox.access.%s: %w", name, err)
			}
		}
		if slices.Contains(s.d.HandWritten, name) {
			hand = append(hand, name)
		}
	}
	sort.Strings(hand)
	return hand, nil
}

// checkImage fails when the worker is connected and lacks the image.
func (s *Dispatcher) checkImage(worker, image string) error {
	if has, known := s.d.Registry.hasImage(worker, image); known && !has {
		return fmt.Errorf("worker %s has no image %q", worker, image)
	}
	return nil
}

// checkPool fails when the worker is connected and lacks the concurrency pool.
func (s *Dispatcher) checkPool(worker, pool string) error {
	if has, known := s.d.Registry.hasPool(worker, pool); known && !has {
		return fmt.Errorf("no worker has concurrency pool %q: worker %s lacks it", pool, worker)
	}
	return nil
}

// checkAgent fails when the worker is connected and lacks the agent; an
// worker that is not connected is not checked (its agents are unknown).
func (s *Dispatcher) checkAgent(worker, agent string) error {
	if agent == "" {
		return nil
	}
	if has, known := s.d.Registry.hasAgent(worker, agent); known && !has {
		if agent == anyAgent {
			return fmt.Errorf("worker %s has no agents", worker)
		}
		return fmt.Errorf("worker %s has no agent %s", worker, agent)
	}
	return nil
}

// send delivers a job to its worker when that worker is connected; otherwise
// the job waits in Unfinished until the worker connects.
func (s *Dispatcher) send(ctx context.Context, job core.Job) error {
	if job.Worker == "" {
		return nil
	}
	err := s.d.Server.SendTo(ctx, job.Worker, core.CPMessage{Job: &job})
	if err != nil && !errors.Is(err, core.ErrNotConnected) {
		return fmt.Errorf("send job: %w", err)
	}
	return nil
}

// redeliver sends the stored result of a finished job to its workflow run
// on the job's topic; a job without a result does nothing. The send is not
// a step, so it changes no recorded step; a duplicate message is harmless.
func (s *Dispatcher) redeliver(ctx context.Context, jobID string) error {
	job, err := s.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return fmt.Errorf("load job: %w", err)
	}
	if job.Result == nil {
		return nil
	}
	return s.d.Registry.deliver(ctx, jobID)
}

// lost is the body of the check step: it redelivers a result stored while
// the run waited (and reports false, so the run goes on to receive it), else
// reports whether the worker of a job has been gone for too long.
func (s *Dispatcher) lost(ctx context.Context, jobID string) (bool, error) {
	if err := s.redeliver(ctx, jobID); err != nil {
		return false, err
	}
	job, err := s.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return false, fmt.Errorf("load job: %w", err)
	}
	if job.Worker == "" {
		return false, nil
	}
	return s.d.Registry.disconnectedFor(job.Worker) > lostAfter, nil
}
