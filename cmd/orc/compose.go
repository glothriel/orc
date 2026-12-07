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
	// github and jira are nil when the integration is not configured;
	// their node types are then not registered.
	github *githubDeps
	jira   *jiraDeps
	slack  *slackDeps
}

// newDeps returns validation-only dependencies with every integration
// present (orc validate without --config).
func newDeps() deps {
	return deps{maps: memory.NewMaps(), defs: memory.NewWorkflows(), contract: newContract(), github: &githubDeps{}, jira: &jiraDeps{}, slack: &slackDeps{}}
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
		{"sleep", nodes.NewSleep()},
		{"map", nodes.NewMap(d.maps, d.defs)},
		{"agent", nodes.NewAgent(d.contract)},
		{"check", nodes.NewCheck()},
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
	if g := d.github; g != nil {
		optional = append(optional,
			entry{"github.pr", nodes.NewGitHubPR(g.prs, g.files, d.manifests, dsl.ParseManifest)},
			entry{"github.comment", nodes.NewGitHubComment(g.comments)},
			entry{"github.labels", nodes.NewGitHubLabels(g.issueLabels)},
			entry{"github.branch.delete", nodes.NewGitHubBranchDelete(g.branches)},
			entry{"github.close", nodes.NewGitHubClose(g.closers)},
			entry{"github.merge", nodes.NewGitHubMerge(g.prs, g.files, d.manifests, dsl.ParseManifest)},
			entry{"repos.catalog", nodes.NewReposCatalog(g.files, d.manifests, dsl.ParseManifest)})
	}
	if j := d.jira; j != nil {
		optional = append(optional, entry{"jira.comment", nodes.NewJiraComment(j.comments)})
	}
	if s := d.slack; s != nil {
		optional = append(optional, entry{"slack.reply", nodes.NewSlackReply(s.replies)},
			entry{"slack.create_thread", nodes.NewSlackCreateThread(s.threads)})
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
