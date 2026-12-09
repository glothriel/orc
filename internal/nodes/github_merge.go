package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitHubMerge merges a pull request.
type GitHubMerge struct {
	prs     PullRequests
	files   RepoFiles
	central core.CentralManifests
	parse   ManifestParser
}

// NewGitHubMerge returns the github.merge node type.
func NewGitHubMerge(prs PullRequests, files RepoFiles, central core.CentralManifests, parse ManifestParser) *GitHubMerge {
	return &GitHubMerge{prs: prs, files: files, central: central, parse: parse}
}

// Ports returns done and failed.
func (*GitHubMerge) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks pr and method.
func (*GitHubMerge) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "pr", kind: kindAny, required: true}, {name: "method", kind: kindString}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute merges pr (org/repo#N, or a number in the workspace repo) with
// method, defaulting to the manifest merge, then squash.
func (n *GitHubMerge) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, num, err := prTarget(attrs["pr"], str(ws, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	method := str(attrs, "method")
	out, err := effect(ctx, x, spec, "merge", func(ctx context.Context) (any, error) {
		if method == "" {
			m, err := manifest(ctx, n.files, n.central, n.parse, repo)
			if err != nil {
				return nil, err
			}
			method = first(m.Merge, "squash")
		}
		if err := n.prs.Merge(ctx, repo, num, method); err != nil {
			return nil, fmt.Errorf("merge %s#%d: %w", repo, num, err)
		}
		return map[string]any{}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
