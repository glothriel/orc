package events

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// StarterDeps are the dependencies of the workflow run starter.
type StarterDeps struct {
	Defs      DefinitionLookup
	Validator InputValidator
	Host      Host
	IDs       core.IDGen
}

// WorkflowRunStarter starts workflow runs of the latest definition with a name
// after validating the input against its input schema (triggers and
// POST /api/workflow-runs).
type WorkflowRunStarter struct {
	d StarterDeps
}

// NewStarter returns the starter.
func NewStarter(d StarterDeps) *WorkflowRunStarter { return &WorkflowRunStarter{d: d} }

// Start starts a workflow run; the ID is <definition>/<8 chars of a new ID>
// unless given.
func (s *WorkflowRunStarter) Start(ctx context.Context, req core.StartRequest) (string, error) {
	def, err := s.d.Defs.Latest(ctx, req.Definition)
	if err != nil {
		return "", fmt.Errorf("start %s: %w", req.Definition, err)
	}
	input := req.Input
	if input == nil {
		input = map[string]any{}
	}
	if err := s.d.Validator.ValidateInput(def, input); err != nil {
		return "", fmt.Errorf("start %s: %w: %w", req.Definition, core.ErrInvalidInput, err)
	}
	id := req.WorkflowRunID
	if id == "" {
		suffix := s.d.IDs.NewID()
		if len(suffix) > 8 {
			suffix = suffix[:8]
		}
		id = def.Name + "/" + suffix
	}
	if err := s.d.Host.Start(ctx, core.RunInput{WorkflowRunID: id, DefinitionHash: def.Hash, Input: input, Subject: req.Subject, TriggerKey: req.TriggerKey}); err != nil {
		return "", fmt.Errorf("start %s: %w", id, err)
	}
	return id, nil
}
