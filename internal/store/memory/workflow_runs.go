package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"orc/internal/core"
)

// WorkflowRuns is an in-memory core.WorkflowRunReader and core.WorkflowRunWriter.
type WorkflowRuns struct {
	mu           sync.Mutex
	workflowRuns map[string]core.WorkflowRun
	states       map[string]core.WorkflowRunState
	locks        map[[2]string]lockClaim
}

type lockClaim struct {
	holder string
	at     time.Time
}

// NewWorkflowRuns returns an empty store.
func NewWorkflowRuns() *WorkflowRuns {
	return &WorkflowRuns{workflowRuns: map[string]core.WorkflowRun{}, states: map[string]core.WorkflowRunState{}, locks: map[[2]string]lockClaim{}}
}

// Create stores a workflow run; an existing ID is left unchanged.
func (s *WorkflowRuns) Create(_ context.Context, inst core.WorkflowRun) error {
	c, err := clone(inst)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workflowRuns[inst.ID]; ok {
		return nil
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	s.workflowRuns[inst.ID] = c
	return nil
}

// SaveState replaces the state of a workflow run.
func (s *WorkflowRuns) SaveState(_ context.Context, st core.WorkflowRunState) error {
	c, err := clone(st)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workflowRuns[st.WorkflowRunID]; !ok {
		return fmt.Errorf("workflow run %s: %w", st.WorkflowRunID, core.ErrNotFound)
	}
	s.states[st.WorkflowRunID] = c
	return nil
}

// Finish records the end of a workflow run.
func (s *WorkflowRuns) Finish(_ context.Context, id string, end core.WorkflowRunEnd) error {
	c, err := clone(end)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.workflowRuns[id]
	if !ok {
		return fmt.Errorf("workflow run %s: %w", id, core.ErrNotFound)
	}
	inst.Status, inst.Output, inst.Error, inst.UpdatedAt = c.Status, c.Output, c.Error, c.At
	s.workflowRuns[id] = inst
	return nil
}

// SetArchived sets the archived flag of the workflow runs, all or none.
func (s *WorkflowRuns) SetArchived(_ context.Context, ids []string, archived bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if _, ok := s.workflowRuns[id]; !ok {
			return fmt.Errorf("workflow run %s: %w", id, core.ErrNotFound)
		}
	}
	for _, id := range ids {
		inst := s.workflowRuns[id]
		inst.Archived = archived
		s.workflowRuns[id] = inst
	}
	return nil
}

// Get returns a workflow run by ID.
func (s *WorkflowRuns) Get(_ context.Context, id string) (core.WorkflowRun, error) {
	s.mu.Lock()
	inst, ok := s.workflowRuns[id]
	s.mu.Unlock()
	if !ok {
		return core.WorkflowRun{}, fmt.Errorf("workflow run %s: %w", id, core.ErrNotFound)
	}
	return clone(inst)
}

// State returns the last saved state of a workflow run.
func (s *WorkflowRuns) State(_ context.Context, id string) (core.WorkflowRunState, error) {
	s.mu.Lock()
	st, ok := s.states[id]
	s.mu.Unlock()
	if !ok {
		return core.WorkflowRunState{}, fmt.Errorf("state %s: %w", id, core.ErrNotFound)
	}
	return clone(st)
}

// List returns workflow runs matching the filter, ordered by ID.
func (s *WorkflowRuns) List(_ context.Context, f core.WorkflowRunFilter) ([]core.WorkflowRun, error) {
	s.mu.Lock()
	var out []core.WorkflowRun
	for _, inst := range s.workflowRuns {
		if matches(inst, f) {
			out = append(out, inst)
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return clone(out)
}

// Active returns running workflow runs of a workflow for a subject.
func (s *WorkflowRuns) Active(ctx context.Context, workflow, subject string) ([]core.WorkflowRun, error) {
	all, err := s.List(ctx, core.WorkflowRunFilter{Status: core.WorkflowRunRunning, Workflow: workflow})
	if err != nil {
		return nil, err
	}
	var out []core.WorkflowRun
	for _, inst := range all {
		if inst.Subject == subject {
			out = append(out, inst)
		}
	}
	return out, nil
}

func matches(inst core.WorkflowRun, f core.WorkflowRunFilter) bool {
	switch {
	case f.Status != "" && inst.Status != f.Status:
		return false
	case f.Workflow != "" && inst.WorkflowName != f.Workflow:
		return false
	case f.ParentID != "" && inst.ParentID != f.ParentID:
		return false
	case f.RootsOnly && inst.ParentID != "":
		return false
	case f.ChildrenOnly && inst.ParentID == "":
		return false
	}
	return true
}

// ClaimLock is the in-memory core.WorkflowRunLocker.
func (s *WorkflowRuns) ClaimLock(_ context.Context, workflow, key, workflowRunID string, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{workflow, key}
	if cur, ok := s.locks[k]; ok && cur.holder != workflowRunID {
		holder, exists := s.workflowRuns[cur.holder]
		switch {
		case exists && holder.Status == core.WorkflowRunRunning:
			return false, nil
		case !exists && now.Sub(cur.at) < core.LockStaleAfter:
			return false, nil
		}
	}
	s.locks[k] = lockClaim{holder: workflowRunID, at: now}
	return true, nil
}

// ReleaseLock deletes the key when the workflow run holds it.
func (s *WorkflowRuns) ReleaseLock(_ context.Context, workflow, key, workflowRunID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{workflow, key}
	if cur, ok := s.locks[k]; ok && cur.holder == workflowRunID {
		delete(s.locks, k)
	}
	return nil
}
