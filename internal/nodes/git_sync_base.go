package nodes

import (
	"context"

	"orc/internal/core"
)

// GitSyncBase merges the manifest base branch into the workspace branch
// (edge job), keeping the base in the branch's history.
type GitSyncBase struct{}

// NewGitSyncBase returns the git.sync-base node type.
func NewGitSyncBase() GitSyncBase { return GitSyncBase{} }

// Ports returns up-to-date, merged, conflict and failed.
func (GitSyncBase) Ports(core.NodeSpec) []string {
	return []string{"up-to-date", "merged", "conflict", PortFailed}
}

// Validate accepts no attributes.
func (GitSyncBase) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, nil)
}

// Execute runs the git.sync-base job.
func (GitSyncBase) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	return runEdgeJob(ctx, x, spec, "git.sync-base", map[string]any{}, "up-to-date", PortFailed)
}
