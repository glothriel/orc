package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitHubBranchDelete deletes a branch of a repository.
type GitHubBranchDelete struct{ branches Branches }

// NewGitHubBranchDelete returns the github.branch.delete node type.
func NewGitHubBranchDelete(branches Branches) *GitHubBranchDelete {
	return &GitHubBranchDelete{branches: branches}
}

// Ports returns done and failed.
func (*GitHubBranchDelete) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks repo and branch.
func (*GitHubBranchDelete) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "repo", kind: kindString, required: true}, {name: "branch", kind: kindString, required: true}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute deletes branch of repo (org/repo) when the CP's push branches
// allow it; a missing allowed branch is done.
func (n *GitHubBranchDelete) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, branch := str(attrs, "repo"), str(attrs, "branch")
	if repo == "" || branch == "" {
		return core.Outcome{}, fmt.Errorf("node %s: repo and branch must not be empty", spec.ID)
	}
	out, err := effect(ctx, x, spec, "delete", func(ctx context.Context) (any, error) {
		if err := n.branches.Delete(ctx, repo, branch); err != nil {
			return nil, fmt.Errorf("delete branch %s of %s: %w", branch, repo, err)
		}
		return map[string]any{"repo": repo, "branch": branch}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

// OutputEffects reports the branch deleted.
func (*GitHubBranchDelete) OutputEffects(output map[string]any) []core.Effect {
	repo, _ := output["repo"].(string)
	branch, _ := output["branch"].(string)
	if repo == "" || branch == "" {
		return nil
	}
	return []core.Effect{{Kind: core.EffectKindBranch, Label: "Branch " + repo + ":" + branch + " deleted"}}
}
