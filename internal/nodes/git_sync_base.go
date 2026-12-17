package nodes

import (
	"context"

	"orc/internal/core"
)

// GitSyncBase merges the manifest base branch into the workspace branch
// (worker job), keeping the base in the branch's history.
type GitSyncBase struct{}

// NewGitSyncBase returns the git.sync-base node type.
func NewGitSyncBase() GitSyncBase { return GitSyncBase{} }

func gitSyncBaseDef() core.NodeDef {
	return core.NodeDef{
		Type:    "git.sync-base",
		Summary: "Merges `origin/<base>` into the workspace branch, where `<base>` is the `base` of the repository's manifest (or its default branch). The base stays in the branch's history.",
		Where:   whereWorker,
		Ports: []core.Port{
			{Name: "up-to-date", When: "the base is already in the branch"},
			{Name: "merged", When: "the base was merged and committed"},
			{Name: "conflict", When: "the merge stopped with conflicts left in the working tree, listed in `.orc/conflicts.md`"},
			{Name: PortFailed, When: "the job could not run"},
		},
		Outputs: []core.Field{
			{Name: "conflicts", Type: "list", Meaning: "the conflicted files"},
			{Name: "error", Type: "string", Meaning: "why the job failed, when it did"},
		},
		Prose: func() string { return gitSyncBaseProse },
	}
}

// Definition returns the definition of the git.sync-base node type.
func (GitSyncBase) Definition() core.NodeDef { return gitSyncBaseDef() }

// Ports returns the declared ports.
func (GitSyncBase) Ports(core.NodeSpec) []string { return portNames(gitSyncBaseDef()) }

// Validate accepts no attributes.
func (GitSyncBase) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, gitSyncBaseDef().Keys)
}

// Execute runs the git.sync-base job.
func (GitSyncBase) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	return runWorkerJob(ctx, x, spec, "git.sync-base", core.PoolLight, map[string]any{}, "up-to-date", PortFailed)
}
