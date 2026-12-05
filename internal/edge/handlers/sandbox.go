package handlers

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// jobGrant grants a job the services of its workflow run's sandbox. Revoke
// the grant when the job ends; the sandbox stays the workflow run's.
func jobGrant(ctx context.Context, sandboxes core.WorkflowRunSandboxes, workflowRunID, jobID string) (core.ServiceSandbox, core.SandboxGrant, error) {
	sb, err := sandboxes.Sandbox(ctx, workflowRunID)
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	grant, err := sb.Grant(core.SandboxAccess{Job: jobID})
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	return sb, grant, nil
}

// orcMCP is the edge's MCP server for the grant's job (core.OrcService).
func orcMCP(grant core.SandboxGrant) core.MCPServer {
	return core.MCPServer{Name: "orc", URL: grant.URLs[core.OrcService], Headers: map[string]string{"Authorization": "Bearer " + grant.Token}}
}
