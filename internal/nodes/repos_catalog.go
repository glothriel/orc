package nodes

import (
	"context"
	"fmt"
	"strings"

	"orc/internal/core"
)

// ReposCatalog lists the repositories of a project (projects.yaml) with
// their manifests.
type ReposCatalog struct {
	files   RepoFiles
	central core.CentralManifests
	parse   ManifestParser
}

// NewReposCatalog returns the repos.catalog node type.
func NewReposCatalog(files RepoFiles, central core.CentralManifests, parse ManifestParser) *ReposCatalog {
	return &ReposCatalog{files: files, central: central, parse: parse}
}

// Ports returns done and failed.
func (*ReposCatalog) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks project.
func (*ReposCatalog) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return append(checkAttrs(spec, []attr{{name: "project", kind: kindString}}), noWorkspace(spec)...)
}

// Execute reads the manifests of the project repositories; project
// defaults to the key prefix of the jira:KEY-N subject.
func (n *ReposCatalog) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	project := str(attrs, "project")
	if project == "" {
		if issue := subjectID(x.WorkflowRun.Subject, "jira"); issue != "" {
			project, _, _ = strings.Cut(issue, "-")
		}
	}
	repos, ok := x.Definition.Projects[project]
	if !ok {
		return core.Outcome{}, fmt.Errorf("node %s: project %q is not in projects.yaml", spec.ID, project)
	}
	out, err := effect(ctx, x, spec, "catalog", func(ctx context.Context) (any, error) {
		list := make([]any, 0, len(repos))
		for _, repo := range repos {
			m, err := manifest(ctx, n.files, n.central, n.parse, repo)
			if err != nil {
				return nil, err
			}
			list = append(list, manifestMap(m))
		}
		return map[string]any{"project": project, "repos": list}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

func manifestMap(m core.RepoManifest) map[string]any {
	list := func(s []string) []any {
		out := make([]any, 0, len(s))
		for _, v := range s {
			out = append(out, v)
		}
		return out
	}
	return map[string]any{"repo": m.Repo, "description": m.Description, "base": m.Base, "merge": m.Merge, "rules": m.Rules,
		"setup": list(m.Setup), "validate": list(m.Validate), "interfaces": list(m.Interfaces)}
}
