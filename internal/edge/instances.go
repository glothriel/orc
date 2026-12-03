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

// InstanceSandboxes keeps one sandbox per instance
// (core.InstanceSandboxes): created by the instance's first job, shared
// by its jobs, destroyed by Release (workspace.release). It knows only
// this process's sandboxes: sweep the driver at start.
type InstanceSandboxes struct {
	sandboxes core.ServiceSandboxes
	mu        sync.Mutex
	slots     map[string]*instanceSlot
}

var _ core.InstanceSandboxes = (*InstanceSandboxes)(nil)

type instanceSlot struct {
	mu       sync.Mutex
	sb       core.ServiceSandbox
	released bool
}

// NewInstanceSandboxes returns the instances' sandboxes, made by
// sandboxes.
func NewInstanceSandboxes(sandboxes core.ServiceSandboxes) *InstanceSandboxes {
	return &InstanceSandboxes{sandboxes: sandboxes, slots: map[string]*instanceSlot{}}
}

// InstanceSandboxID names the sandbox of an instance: instance IDs are
// long and carry characters drivers do not take.
func InstanceSandboxID(instanceID string) string {
	sum := sha256.Sum256([]byte(instanceID))
	return "inst-" + hex.EncodeToString(sum[:8])
}

// Sandbox returns the instance's sandbox, creating it on first use.
func (s *InstanceSandboxes) Sandbox(ctx context.Context, instanceID string) (core.ServiceSandbox, error) {
	s.mu.Lock()
	slot, ok := s.slots[instanceID]
	if !ok {
		slot = &instanceSlot{}
		s.slots[instanceID] = slot
	}
	s.mu.Unlock()
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.released {
		return nil, fmt.Errorf("instance %s: %w", instanceID, core.ErrReleased)
	}
	if slot.sb == nil {
		sb, err := s.sandboxes.Create(ctx, core.SandboxSpec{ID: InstanceSandboxID(instanceID)})
		if err != nil {
			return nil, fmt.Errorf("instance %s sandbox: %w", instanceID, err)
		}
		slot.sb = sb
	}
	return slot.sb, nil
}

// Release destroys the instance's sandbox.
func (s *InstanceSandboxes) Release(ctx context.Context, instanceID string) error {
	s.mu.Lock()
	slot, ok := s.slots[instanceID]
	if !ok {
		// a release before any job, or a repeated one: nothing may be
		// created after it either
		slot = &instanceSlot{}
		s.slots[instanceID] = slot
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
		return fmt.Errorf("instance %s sandbox: %w", instanceID, err)
	}
	return nil
}

// Exec returns an Exec of the instance's sandbox with a grant of access.
func (s *InstanceSandboxes) Exec(ctx context.Context, instanceID string, access core.SandboxAccess) (core.Exec, func(), error) {
	sb, err := s.Sandbox(ctx, instanceID)
	if err != nil {
		return nil, nil, err
	}
	grant, err := sb.Grant(access)
	if err != nil {
		return nil, nil, fmt.Errorf("instance %s sandbox: %w", instanceID, err)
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
