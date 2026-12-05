package memory

import (
	"context"
	"fmt"
	"sync"

	"orc/internal/core"
)

// Workflows is an in-memory core.WorkflowStore.
type Workflows struct {
	mu     sync.Mutex
	byHash map[string]core.Workflow
	latest map[string]string
}

// NewWorkflows returns an empty store.
func NewWorkflows() *Workflows {
	return &Workflows{byHash: map[string]core.Workflow{}, latest: map[string]string{}}
}

// Put stores a workflow and makes it the latest of its name.
func (s *Workflows) Put(_ context.Context, def core.Workflow) error {
	c, err := clone(def)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byHash[def.Hash] = c
	s.latest[def.Name] = def.Hash
	return nil
}

// Get returns a workflow by hash.
func (s *Workflows) Get(_ context.Context, hash string) (core.Workflow, error) {
	s.mu.Lock()
	def, ok := s.byHash[hash]
	s.mu.Unlock()
	if !ok {
		return core.Workflow{}, fmt.Errorf("workflow %s: %w", hash, core.ErrNotFound)
	}
	return clone(def)
}

// Latest returns the latest workflow with the name.
func (s *Workflows) Latest(ctx context.Context, name string) (core.Workflow, error) {
	s.mu.Lock()
	hash, ok := s.latest[name]
	s.mu.Unlock()
	if !ok {
		return core.Workflow{}, fmt.Errorf("workflow %q: %w", name, core.ErrNotFound)
	}
	return s.Get(ctx, hash)
}
