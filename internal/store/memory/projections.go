package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"orc/internal/core"
)

type runKey struct {
	workflowRun, node string
	number            int
}

// NodeRuns is an in-memory core.NodeRunStore.
type NodeRuns struct {
	mu   sync.Mutex
	runs map[runKey]core.NodeRun
}

// NewNodeRuns returns an empty store.
func NewNodeRuns() *NodeRuns {
	return &NodeRuns{runs: map[runKey]core.NodeRun{}}
}

// Upsert stores a node run by workflow run, node and node run.
func (s *NodeRuns) Upsert(_ context.Context, run core.NodeRun) error {
	c, err := clone(run)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[runKey{run.WorkflowRunID, run.NodeID, run.Number}] = c
	return nil
}

// List returns runs of a workflow run ordered by start time, node and node run.
func (s *NodeRuns) List(_ context.Context, workflowRunID string) ([]core.NodeRun, error) {
	s.mu.Lock()
	var out []core.NodeRun
	for k, r := range s.runs {
		if k.workflowRun == workflowRunID {
			out = append(out, r)
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		if a.NodeID != b.NodeID {
			return a.NodeID < b.NodeID
		}
		return a.Number < b.Number
	})
	return clone(out)
}

type mapKey struct{ workflowRun, node string }

// Maps is an in-memory core.MapStore.
type Maps struct {
	mu   sync.Mutex
	exps map[mapKey]core.MapExpansion
}

// NewMaps returns an empty store.
func NewMaps() *Maps {
	return &Maps{exps: map[mapKey]core.MapExpansion{}}
}

// Upsert stores an expansion by workflow run and node.
func (s *Maps) Upsert(_ context.Context, exp core.MapExpansion) error {
	c, err := clone(exp)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exps[mapKey{exp.WorkflowRunID, exp.NodeID}] = c
	return nil
}

// Get returns the expansion of a map node.
func (s *Maps) Get(_ context.Context, workflowRunID, nodeID string) (core.MapExpansion, error) {
	s.mu.Lock()
	exp, ok := s.exps[mapKey{workflowRunID, nodeID}]
	s.mu.Unlock()
	if !ok {
		return core.MapExpansion{}, fmt.Errorf("map %s/%s: %w", workflowRunID, nodeID, core.ErrNotFound)
	}
	return clone(exp)
}

// List returns all expansions of a workflow run ordered by node.
func (s *Maps) List(_ context.Context, workflowRunID string) ([]core.MapExpansion, error) {
	s.mu.Lock()
	var out []core.MapExpansion
	for k, e := range s.exps {
		if k.workflowRun == workflowRunID {
			out = append(out, e)
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return clone(out)
}
