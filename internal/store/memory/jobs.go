package memory

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"orc/internal/core"
)

// Jobs is an in-memory core.JobStore.
type Jobs struct {
	mu    sync.Mutex
	jobs  map[string]core.Job
	order []string
}

// NewJobs returns an empty store.
func NewJobs() *Jobs {
	return &Jobs{jobs: map[string]core.Job{}}
}

// Put stores a job, keeping an existing result.
func (s *Jobs) Put(_ context.Context, job core.Job) error {
	c, err := clone(job)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.jobs[job.ID]; ok {
		if old.Result != nil {
			c.Result = old.Result
		}
	} else {
		s.order = append(s.order, job.ID)
	}
	s.jobs[job.ID] = c
	return nil
}

// Get returns a job.
func (s *Jobs) Get(_ context.Context, id string) (core.Job, error) {
	s.mu.Lock()
	job, ok := s.jobs[id]
	s.mu.Unlock()
	if !ok {
		return core.Job{}, fmt.Errorf("job %s: %w", id, core.ErrNotFound)
	}
	return clone(job)
}

// SetResult stores the first result of a job.
func (s *Jobs) SetResult(_ context.Context, id string, res core.JobResult) (bool, error) {
	c, err := clone(res)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return false, fmt.Errorf("job %s: %w", id, core.ErrNotFound)
	}
	if job.Result != nil {
		return false, nil
	}
	job.Result = &c
	s.jobs[id] = job
	return true, nil
}

// Unfinished lists jobs of a worker without a result.
func (s *Jobs) Unfinished(_ context.Context, worker string) ([]core.Job, error) {
	s.mu.Lock()
	var out []core.Job
	for _, id := range s.order {
		if j := s.jobs[id]; j.Result == nil && j.Worker == worker {
			out = append(out, j)
		}
	}
	s.mu.Unlock()
	return clone(out)
}

// JobEvents is an in-memory core.JobEventStore.
type JobEvents struct {
	mu     sync.Mutex
	events map[string][]core.JobEvent
}

// NewJobEvents returns an empty store.
func NewJobEvents() *JobEvents {
	return &JobEvents{events: map[string][]core.JobEvent{}}
}

// Append adds an event with a growing seq.
func (s *JobEvents) Append(_ context.Context, ev core.JobEvent) error {
	c, err := clone(ev)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.events[ev.JobID]
	if n := len(list); n > 0 && list[n-1].Seq >= ev.Seq {
		return fmt.Errorf("job %s event %d: %w", ev.JobID, ev.Seq, core.ErrAlreadyExists)
	}
	s.events[ev.JobID] = append(list, c)
	return nil
}

// After returns events after a seq.
func (s *JobEvents) After(_ context.Context, jobID string, after int64) ([]core.JobEvent, error) {
	s.mu.Lock()
	var out []core.JobEvent
	for _, ev := range s.events[jobID] {
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	s.mu.Unlock()
	return clone(out)
}

// Affinity is an in-memory core.AffinityStore.
type Affinity struct {
	mu      sync.Mutex
	workers map[[2]string]string
}

// NewAffinity returns an empty store.
func NewAffinity() *Affinity {
	return &Affinity{workers: map[[2]string]string{}}
}

// Get returns the worker of an (workflow run, repo) pair.
func (s *Affinity) Get(_ context.Context, workflowRunID, repo string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.workers[[2]string{workflowRunID, repo}]
	if !ok {
		return "", fmt.Errorf("affinity %s/%s: %w", workflowRunID, repo, core.ErrNotFound)
	}
	return e, nil
}

// Put records the worker of an (workflow run, repo) pair.
func (s *Affinity) Put(_ context.Context, workflowRunID, repo, worker string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workers[[2]string{workflowRunID, repo}] = worker
	return nil
}

// Workers returns the distinct workers of a workflow run, sorted.
func (s *Affinity) Workers(_ context.Context, workflowRunID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for k, e := range s.workers {
		if k[0] == workflowRunID && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	slices.Sort(out)
	return out, nil
}
