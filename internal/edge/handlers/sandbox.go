package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"orc/internal/core"
)

// sandboxID names the sandbox of a job: job IDs are long and carry
// characters drivers do not take.
func sandboxID(jobID string) string {
	sum := sha256.Sum256([]byte(jobID))
	return "job-" + hex.EncodeToString(sum[:8])
}

// openAgent creates the job's sandbox and opens the agent in it; closing
// the returned session stops the agent and destroys the sandbox.
func openAgent(ctx context.Context, sandboxes core.SandboxDriver, runner core.AgentRunner, jobID string, spec core.AgentSpec) (core.AgentSession, error) {
	sb, err := sandboxes.Create(ctx, core.SandboxSpec{ID: sandboxID(jobID)})
	if err != nil {
		return nil, fmt.Errorf("agent sandbox: %w", err)
	}
	spec.Sandbox = sb
	session, err := runner.Open(ctx, spec)
	if err != nil {
		_ = sb.Destroy(context.WithoutCancel(ctx))
		return nil, err
	}
	return &sandboxedSession{AgentSession: session, sandbox: sb}, nil
}

// sandboxedSession is an agent session that owns its sandbox.
type sandboxedSession struct {
	core.AgentSession
	sandbox core.Sandbox
}

// Close stops the agent, then destroys the sandbox.
func (s *sandboxedSession) Close() error {
	err := s.AgentSession.Close()
	if derr := s.sandbox.Destroy(context.Background()); derr != nil && err == nil {
		err = fmt.Errorf("agent sandbox: %w", derr)
	}
	return err
}
