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

// jobSandbox creates the job's sandbox and grants the job its services.
// Release both with releaseSandbox.
func jobSandbox(ctx context.Context, sandboxes core.ServiceSandboxes, jobID string) (core.ServiceSandbox, core.SandboxGrant, error) {
	sb, err := sandboxes.Create(ctx, core.SandboxSpec{ID: sandboxID(jobID)})
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	grant, err := sb.Grant(core.SandboxAccess{Job: jobID})
	if err != nil {
		_ = sb.Destroy(context.WithoutCancel(ctx))
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	return sb, grant, nil
}

// releaseSandbox revokes the grant and destroys the job's sandbox, also
// when the job's context is over.
func releaseSandbox(ctx context.Context, sb core.ServiceSandbox, grant core.SandboxGrant) {
	sb.Revoke(grant.Token)
	_ = sb.Destroy(context.WithoutCancel(ctx))
}

// orcMCP is the edge's MCP server for the grant's job (core.OrcService).
func orcMCP(grant core.SandboxGrant) core.MCPServer {
	return core.MCPServer{Name: "orc", URL: grant.URLs[core.OrcService], Headers: map[string]string{"Authorization": "Bearer " + grant.Token}}
}
