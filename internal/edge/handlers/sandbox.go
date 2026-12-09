package handlers

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// jobGrant grants a job the named gateways of its workflow run's sandbox. Revoke
// the grant when the job ends; the sandbox stays the workflow run's.
func jobGrant(ctx context.Context, sandboxes core.WorkflowRunSandboxes, sandboxRunID, jobID string, gateways ...string) (core.GatewaySandbox, core.SandboxGrant, error) {
	sb, err := sandboxes.Sandbox(ctx, sandboxRunID)
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	grant, err := sb.Grant(gatewayAccess(jobID, gateways...))
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	return sb, grant, nil
}

// orcMCP is the edge's MCP server for the grant's job (core.ToolServer).
func orcMCP(grant core.SandboxGrant) core.MCPServer {
	return core.MCPServer{Name: "orc", URL: grant.URLs[core.ToolServer], Headers: map[string]string{"Authorization": "Bearer " + grant.Token}}
}

// agentGateways are the gateways an agent's job is granted: git, the tool
// server and the agent's proxies (agents.<name>.proxies); an agent without
// proxies gets no model proxy.
func agentGateways(proxies map[string][]string, agent string) []string {
	return append([]string{core.GitProxy, core.ToolServer}, proxies[agent]...)
}

// gatewayAccess is the access of a job to the named gateways: proxies
// (without settings) and the tool server.
func gatewayAccess(jobID string, gateways ...string) core.SandboxAccess {
	access := core.SandboxAccess{Job: jobID}
	for _, g := range gateways {
		if g == core.ToolServer {
			access.Tools = true
			continue
		}
		if access.Egress == nil {
			access.Egress = map[string]map[string]any{}
		}
		access.Egress[g] = map[string]any{}
	}
	return access
}
