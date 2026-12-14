package nodes

import (
	"context"
	"fmt"
	"sort"

	"orc/internal/core"
)

// GitHubWorkflowDispatch starts a GitHub workflow (workflow_dispatch).
type GitHubWorkflowDispatch struct {
	def  core.NodeDef
	runs WorkflowRuns
}

// NewGitHubWorkflowDispatch returns the github.workflow_dispatch node type.
func NewGitHubWorkflowDispatch(def core.NodeDef, runs WorkflowRuns) *GitHubWorkflowDispatch {
	return &GitHubWorkflowDispatch{def: def, runs: runs}
}

// Ports returns the declared ports.
func (n *GitHubWorkflowDispatch) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks repo, workflow, ref and inputs.
func (n *GitHubWorkflowDispatch) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute starts the GitHub workflow and outputs repo, run_id and url of
// the GitHub workflow run it started. The dispatch ID is created in its own
// durable step, so a replay of the dispatch step reuses it.
func (n *GitHubWorkflowDispatch) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, workflow, ref := str(attrs, "repo"), str(attrs, "workflow"), str(attrs, "ref")
	if repo == "" || workflow == "" {
		return core.Outcome{}, fmt.Errorf("node %s: repo and workflow must not be empty", spec.ID)
	}
	inputs := map[string]string{}
	if m, ok := attrs["inputs"].(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			inputs[k] = str(m, k)
		}
	}
	idOut, err := effect(ctx, x, spec, "dispatch-id", func(context.Context) (any, error) {
		return map[string]any{"id": marker(x)}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	out, err := effect(ctx, x, spec, "dispatch", func(ctx context.Context) (any, error) {
		r, err := n.runs.Dispatch(ctx, repo, workflow, ref, inputs, str(idOut, "id"))
		if err != nil {
			return nil, fmt.Errorf("dispatch %s of %s: %w", workflow, repo, err)
		}
		return map[string]any{"repo": r.Repo, "run_id": r.ID, "url": r.URL}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
