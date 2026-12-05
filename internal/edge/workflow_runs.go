package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"
	"sync"

	"orc/internal/core"
)

// WorkflowRunSandboxes keeps one sandbox per workflow run
// (core.WorkflowRunSandboxes): created by the workflow run's first job, shared
// by its jobs, destroyed by Release (workspace.release). It knows only
// this process's sandboxes: sweep the driver at start.
type WorkflowRunSandboxes struct {
	sandboxes core.ServiceSandboxes
	mu        sync.Mutex
	slots     map[string]*workflowRunSlot
}

var _ core.WorkflowRunSandboxes = (*WorkflowRunSandboxes)(nil)

type workflowRunSlot struct {
	mu       sync.Mutex
	sb       core.ServiceSandbox
	released bool
}

// NewWorkflowRunSandboxes returns the workflow runs' sandboxes, made by
// sandboxes.
func NewWorkflowRunSandboxes(sandboxes core.ServiceSandboxes) *WorkflowRunSandboxes {
	return &WorkflowRunSandboxes{sandboxes: sandboxes, slots: map[string]*workflowRunSlot{}}
}

// WorkflowRunSandboxID names the sandbox of a workflow run: workflow run IDs are
// long and carry characters drivers do not take.
func WorkflowRunSandboxID(workflowRunID string) string {
	sum := sha256.Sum256([]byte(workflowRunID))
	return "inst-" + hex.EncodeToString(sum[:8])
}

// Sandbox returns the workflow run's sandbox, creating it on first use.
func (s *WorkflowRunSandboxes) Sandbox(ctx context.Context, workflowRunID string) (core.ServiceSandbox, error) {
	s.mu.Lock()
	slot, ok := s.slots[workflowRunID]
	if !ok {
		slot = &workflowRunSlot{}
		s.slots[workflowRunID] = slot
	}
	s.mu.Unlock()
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.released {
		return nil, fmt.Errorf("workflow run %s: %w", workflowRunID, core.ErrReleased)
	}
	if slot.sb == nil {
		sb, err := s.sandboxes.Create(ctx, core.SandboxSpec{ID: WorkflowRunSandboxID(workflowRunID)})
		if err != nil {
			return nil, fmt.Errorf("workflow run %s sandbox: %w", workflowRunID, err)
		}
		slot.sb = sb
	}
	return slot.sb, nil
}

// Release destroys the workflow run's sandbox.
func (s *WorkflowRunSandboxes) Release(ctx context.Context, workflowRunID string) error {
	s.mu.Lock()
	slot, ok := s.slots[workflowRunID]
	if !ok {
		// a release before any job, or a repeated one: nothing may be
		// created after it either
		slot = &workflowRunSlot{}
		s.slots[workflowRunID] = slot
	}
	s.mu.Unlock()
	slot.mu.Lock()
	defer slot.mu.Unlock()
	slot.released = true
	sb := slot.sb
	slot.sb = nil
	if sb == nil {
		return nil
	}
	if err := sb.Destroy(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("workflow run %s sandbox: %w", workflowRunID, err)
	}
	return nil
}

// Exec returns an Exec of the workflow run's sandbox with a grant of access.
func (s *WorkflowRunSandboxes) Exec(ctx context.Context, workflowRunID string, access core.SandboxAccess) (core.Exec, func(), error) {
	sb, err := s.Sandbox(ctx, workflowRunID)
	if err != nil {
		return nil, nil, err
	}
	grant, err := sb.Grant(access)
	if err != nil {
		return nil, nil, fmt.Errorf("workflow run %s sandbox: %w", workflowRunID, err)
	}
	var once sync.Once
	return SandboxExec{Sandbox: sb, Env: grant.Env}, func() { once.Do(func() { sb.Revoke(grant.Token) }) }, nil
}

// SandboxExec is a core.Exec whose commands run in a sandbox, with Env
// (a grant's) under each command's own.
type SandboxExec struct {
	Sandbox core.Sandbox
	Env     map[string]string
}

var _ core.Exec = SandboxExec{}

// Run runs the command in the sandbox; a non-zero exit code is not an
// error. Shell runs Command through "bash -lc".
func (e SandboxExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	args := append([]string{spec.Command}, spec.Args...)
	if spec.Shell {
		args = []string{"bash", "-lc", spec.Command}
	}
	env := maps.Clone(e.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, kv := range spec.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	var stdout, stderr bytes.Buffer
	code, err := e.Sandbox.Exec(ctx, core.SandboxExec{Args: args, Env: env, Dir: spec.Dir, Stdout: &stdout, Stderr: &stderr})
	res := core.ExecResult{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}
	if ctx.Err() != nil {
		return res, fmt.Errorf("exec %s: %w", args[0], ctx.Err())
	}
	if err != nil {
		return res, fmt.Errorf("exec %s: %w", args[0], err)
	}
	return res, nil
}
