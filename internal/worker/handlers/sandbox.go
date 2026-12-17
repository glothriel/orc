package handlers

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"orc/internal/core"
)

// Base is what the jobs of a worker share whatever their node. The git host
// proxy is granted to every job, the tool server with it.
type Base struct {
	// GitProxy is the name of the git host proxy, the gateway through which
	// git reaches the repositories' hosts.
	GitProxy string
	// DefaultAgent is the agent of a job that names none.
	DefaultAgent string
}

// agentName is the agent of a job that asks for name.
func (b Base) agentName(name string) string {
	if name == "" {
		return b.DefaultAgent
	}
	return name
}

// access is the access of a job: the git host proxy, the tool server, the
// repositories of the workspace and egress (proxy name to settings). A grant
// is built per job and never inherited from an earlier one.
func (b Base) access(jobID string, ws core.WorkspaceDir, egress map[string]map[string]any) core.SandboxAccess {
	a := core.SandboxAccess{Job: jobID, Tools: true, Egress: map[string]map[string]any{b.GitProxy: {}}}
	for name, settings := range egress {
		if settings == nil {
			settings = map[string]any{}
		}
		a.Egress[name] = settings
	}
	for _, r := range ws.Repos {
		a.Repos = append(a.Repos, r.Repo)
	}
	return a
}

// mergeEgress merges egress maps in order, a later map's settings of a name
// replacing an earlier one's.
func mergeEgress(maps_ ...map[string]map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, m := range maps_ {
		maps.Copy(out, m)
	}
	return out
}

// emitGrant records what a job's grant holds as the job event grant.
func emitGrant(ctx context.Context, sink core.ProgressSink, egress map[string]map[string]any, capabilities []string) {
	if egress == nil {
		egress = map[string]map[string]any{}
	}
	if capabilities == nil {
		capabilities = []string{}
	}
	_ = sink.Emit(ctx, "grant", map[string]any{"egress": egress, "capabilities": capabilities})
}

// jobGrant grants a job access in its workflow run's sandbox. Revoke the
// grant when the job ends; the sandbox stays the workflow run's.
func jobGrant(ctx context.Context, sandboxes core.WorkflowRunSandboxes, sandboxRunID string, access core.SandboxAccess) (core.GatewaySandbox, core.SandboxGrant, error) {
	sb, err := sandboxes.Sandbox(ctx, sandboxRunID)
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	grant, err := sb.Grant(access)
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("agent sandbox: %w", err)
	}
	return sb, grant, nil
}

// orcMCP is the worker's MCP server for the grant's job (core.ToolServer).
func orcMCP(grant core.SandboxGrant) core.MCPServer {
	return core.MCPServer{Name: "orc", URL: grant.URLs[core.ToolServer], Headers: map[string]string{"Authorization": "Bearer " + grant.Token}}
}

// sortedNames are the keys of a map, sorted.
func sortedNames[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
