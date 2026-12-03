package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"

	"orc/internal/core"
)

// ResultService is the sandbox service through which the agent's MCP
// server (submit_result, send_to_workflow) reaches the edge's collector.
const ResultService = "orc"

// sandboxID names the sandbox of a job: job IDs are long and carry
// characters drivers do not take.
func sandboxID(jobID string) string {
	sum := sha256.Sum256([]byte(jobID))
	return "job-" + hex.EncodeToString(sum[:8])
}

// jobSandbox creates the job's sandbox and listens on its result
// service; the agent reaches the listener at addr. Destroy the sandbox
// with destroySandbox.
func jobSandbox(ctx context.Context, sandboxes core.SandboxDriver, jobID string) (core.Sandbox, net.Listener, string, error) {
	sb, err := sandboxes.Create(ctx, core.SandboxSpec{ID: sandboxID(jobID), Services: []string{ResultService}})
	if err != nil {
		return nil, nil, "", fmt.Errorf("agent sandbox: %w", err)
	}
	lis, addr, err := sb.Listen(ResultService)
	if err != nil {
		destroySandbox(ctx, sb)
		return nil, nil, "", fmt.Errorf("agent sandbox: %w", err)
	}
	return sb, lis, addr, nil
}

// destroySandbox destroys a job's sandbox, also when the job's context
// is over.
func destroySandbox(ctx context.Context, sb core.Sandbox) {
	_ = sb.Destroy(context.WithoutCancel(ctx))
}
