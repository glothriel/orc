package edge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
