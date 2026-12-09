package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// ProjectRepos returns the repositories of a project; ok is false for an
// unknown project.
type ProjectRepos func(project string) (repos []string, ok bool)

// SubjectProject returns the project of a subject; ok is false for a
// subject without one.
type SubjectProject func(subject string) (project string, ok bool)

// ReposCatalog lists the repositories of a project (plugins.<name>.projects)
// with their manifests.
type ReposCatalog struct {
	repos   ProjectRepos
	project SubjectProject
	files   RepoFiles
	central core.CentralManifests
	parse   ManifestParser
}

// NewReposCatalog returns the repos.catalog node type: repos and project
// come from the project catalog, files from the git host.
func NewReposCatalog(repos ProjectRepos, project SubjectProject, files RepoFiles, central core.CentralManifests, parse ManifestParser) *ReposCatalog {
	return &ReposCatalog{repos: repos, project: project, files: files, central: central, parse: parse}
}

// Ports returns done and failed.
func (*ReposCatalog) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks project.
func (*ReposCatalog) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return append(append(checkAttrs(spec, []attr{{name: "project", kind: kindString}}), noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute reads the manifests of the project repositories; project
// defaults to the project of the subject of the workflow run.
func (n *ReposCatalog) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	project := str(attrs, "project")
	if project == "" {
		if n.project != nil {
			project, _ = n.project(x.WorkflowRun.Subject)
		}
	}
	var repos []string
	ok := false
	if n.repos != nil {
		repos, ok = n.repos(project)
	}
	if !ok {
		return core.Outcome{}, fmt.Errorf("node %s: project %q is not in the project catalog", spec.ID, project)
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
