package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitHubPR creates or updates the pull request of a branch.
type GitHubPR struct {
	prs     PullRequests
	files   RepoFiles
	central core.CentralManifests
	parse   ManifestParser
}

// NewGitHubPR returns the github.pr node type.
func NewGitHubPR(prs PullRequests, files RepoFiles, central core.CentralManifests, parse ManifestParser) *GitHubPR {
	return &GitHubPR{prs: prs, files: files, central: central, parse: parse}
}

// Ports returns done and failed.
func (*GitHubPR) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// OutputLink names the url output as the pull request link.
func (*GitHubPR) OutputLink(core.NodeSpec) (string, core.Link, bool) {
	return "url", core.Link{Label: "Pull request", System: "github", Kind: core.LinkKindPullRequest}, true
}

// Validate checks the attributes; workspace is accepted.
func (*GitHubPR) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, []attr{{name: "title", kind: kindString}, {name: "body", kind: kindString}, {name: "labels", kind: kindAny},
		{name: "repo", kind: kindString}, {name: "head", kind: kindString}, {name: "base", kind: kindString}})
}

// Execute ensures the pull request. repo, head and base default to the
// the workspace's only writable repository, its branch and from; base then to the manifest base.
func (n *GitHubPR) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	def := wsDefault(ws)
	pr := core.PullRequestSpec{Repo: first(str(attrs, "repo"), def.Repo), Head: first(str(attrs, "head"), def.Branch),
		Base: first(str(attrs, "base"), def.From), Title: str(attrs, "title"), Body: str(attrs, "body")}
	if pr.Repo == "" || pr.Head == "" {
		return core.Outcome{}, fmt.Errorf("node %s: repo and head are required (attributes or the workspace's only writable repository with a branch)", spec.ID)
	}
	pr.Title = first(pr.Title, pr.Head)
	if l, ok := attrs["labels"]; ok && l != nil {
		labels, ok := stringOrList(l)
		if !ok {
			return core.Outcome{}, fmt.Errorf("node %s: labels must render to a string or a list of strings", spec.ID)
		}
		pr.Labels = labels
	}
	out, err := effect(ctx, x, spec, "pr", func(ctx context.Context) (any, error) {
		if pr.Base == "" {
			m, err := manifest(ctx, n.files, n.central, n.parse, pr.Repo)
			if err != nil {
				return nil, err
			}
			pr.Base = m.Base
		}
		res, err := n.prs.Ensure(ctx, pr)
		if err != nil {
			return nil, fmt.Errorf("pull request: %w", err)
		}
		return map[string]any{"pr": res.Number, "url": res.URL, "repo": pr.Repo, "base": pr.Base}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
