package main

import (
	"orc/internal/agent/result"
	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/nodes"
	"orc/internal/store/memory"
)

// deps are the shared dependencies of node types. newDeps uses in-memory
// stores (validation only); orc dev/cp pass the SQLite ones.
type deps struct {
	maps     core.MapStore
	defs     core.WorkflowStore
	contract nodes.ContractRenderer
	// manifests are the central repository manifests (nil: none).
	manifests core.CentralManifests
	// files reads repository files from the git host (nil: none); catalog
	// registers repos.catalog with the project catalog (repos and project)
	// and the files.
	files   nodes.RepoFiles
	catalog bool
	repos   nodes.ProjectRepos
	project nodes.SubjectProject
	// plugins are the node types of plugins, by node type name.
	plugins map[string]core.NodeType
}

// newDeps returns validation-only dependencies with every integration
// present (orc validate without --config).
func newDeps() deps {
	return deps{maps: memory.NewMaps(), defs: memory.NewWorkflows(), contract: newContract(), plugins: offlineNodeTypes(newPluginRegistry(), nil), catalog: offlineCatalog(newPluginRegistry(), nil)}
}

// newNodeTypes registers every node type: one line per type.
func newNodeTypes(d deps) (*core.Registry[core.NodeType], error) {
	reg := core.NewRegistry[core.NodeType]()
	for _, r := range []struct {
		name string
		typ  core.NodeType
	}{
		{"end", nodes.NewEnd()},
		{"script", nodes.NewScript()},
		{"wait", nodes.NewWait()},
		{"map", nodes.NewMap(d.maps, d.defs)},
		{"agent", nodes.NewAgent(d.contract)},
		{"shell", nodes.NewShell()},
		{"git.sync-base", nodes.NewGitSyncBase()},
		{"git.rebase", nodes.NewGitRebase()},
		{"git.push", nodes.NewGitPush()},
	} {
		if err := reg.Register(r.name, r.typ); err != nil {
			return nil, err
		}
	}
	type entry struct {
		name string
		typ  core.NodeType
	}
	var optional []entry
	if d.catalog {
		optional = append(optional, entry{"repos.catalog", nodes.NewReposCatalog(d.repos, d.project, d.files, d.manifests, dsl.ParseManifest)})
	}
	for name, typ := range d.plugins {
		optional = append(optional, entry{name, typ})
	}
	for _, r := range optional {
		if err := reg.Register(r.name, r.typ); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

// newContract returns the agent contract renderer; the template is
// embedded, so a parse error is a build defect reported at first use.
func newContract() nodes.ContractRenderer {
	c, err := result.NewContract()
	if err != nil {
		return brokenContract{err: err}
	}
	return c
}

type brokenContract struct{ err error }

func (b brokenContract) Render([]string) (string, error) { return "", b.err }
