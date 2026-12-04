package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"orc/internal/core"
)

// Instances is an in-memory core.InstanceReader and core.InstanceWriter.
type Instances struct {
	mu        sync.Mutex
	instances map[string]core.Instance
	states    map[string]core.InstanceState
}

// NewInstances returns an empty store.
func NewInstances() *Instances {
	return &Instances{instances: map[string]core.Instance{}, states: map[string]core.InstanceState{}}
}

// Create stores an instance; an existing ID is left unchanged.
func (s *Instances) Create(_ context.Context, inst core.Instance) error {
	c, err := clone(inst)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[inst.ID]; ok {
		return nil
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	s.instances[inst.ID] = c
	return nil
}

// SaveState replaces the state of an instance.
func (s *Instances) SaveState(_ context.Context, st core.InstanceState) error {
	c, err := clone(st)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[st.InstanceID]; !ok {
		return fmt.Errorf("instance %s: %w", st.InstanceID, core.ErrNotFound)
	}
	s.states[st.InstanceID] = c
	return nil
}

// Finish records the end of an instance.
func (s *Instances) Finish(_ context.Context, id string, end core.InstanceEnd) error {
	c, err := clone(end)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[id]
	if !ok {
		return fmt.Errorf("instance %s: %w", id, core.ErrNotFound)
	}
	inst.Status, inst.Output, inst.Error, inst.UpdatedAt = c.Status, c.Output, c.Error, c.At
	s.instances[id] = inst
	return nil
}

// SetArchived sets the archived flag of the instances, all or none.
func (s *Instances) SetArchived(_ context.Context, ids []string, archived bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if _, ok := s.instances[id]; !ok {
			return fmt.Errorf("instance %s: %w", id, core.ErrNotFound)
		}
	}
	for _, id := range ids {
		inst := s.instances[id]
		inst.Archived = archived
		s.instances[id] = inst
	}
	return nil
}

// Get returns an instance by ID.
func (s *Instances) Get(_ context.Context, id string) (core.Instance, error) {
	s.mu.Lock()
	inst, ok := s.instances[id]
	s.mu.Unlock()
	if !ok {
		return core.Instance{}, fmt.Errorf("instance %s: %w", id, core.ErrNotFound)
	}
	return clone(inst)
}

// State returns the last saved state of an instance.
func (s *Instances) State(_ context.Context, id string) (core.InstanceState, error) {
	s.mu.Lock()
	st, ok := s.states[id]
	s.mu.Unlock()
	if !ok {
		return core.InstanceState{}, fmt.Errorf("state %s: %w", id, core.ErrNotFound)
	}
	return clone(st)
}

// List returns instances matching the filter, ordered by ID.
func (s *Instances) List(_ context.Context, f core.InstanceFilter) ([]core.Instance, error) {
	s.mu.Lock()
	var out []core.Instance
	for _, inst := range s.instances {
		if matches(inst, f) {
			out = append(out, inst)
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return clone(out)
}

// Active returns running instances of a definition for a subject.
func (s *Instances) Active(ctx context.Context, definition, subject string) ([]core.Instance, error) {
	all, err := s.List(ctx, core.InstanceFilter{Status: core.InstanceRunning, Definition: definition})
	if err != nil {
		return nil, err
	}
	var out []core.Instance
	for _, inst := range all {
		if inst.Subject == subject {
			out = append(out, inst)
		}
	}
	return out, nil
}

func matches(inst core.Instance, f core.InstanceFilter) bool {
	switch {
	case f.Status != "" && inst.Status != f.Status:
		return false
	case f.Definition != "" && inst.DefinitionName != f.Definition:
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
