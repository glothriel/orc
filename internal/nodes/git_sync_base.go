package nodes

import (
	"context"

	"orc/internal/core"
)

// GitSyncBase merges a branch (from, default the manifest base) into the
// workspace branch (edge job).
type GitSyncBase struct{}

// NewGitSyncBase returns the git.sync-base node type.
func NewGitSyncBase() GitSyncBase { return GitSyncBase{} }

// Ports returns up-to-date, merged, conflict and failed.
func (GitSyncBase) Ports(core.NodeSpec) []string {
	return []string{"up-to-date", "merged", "conflict", PortFailed}
}

// Validate checks from.
func (GitSyncBase) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, []attr{{name: "from", kind: kindString}})
}

// Execute runs the git.sync-base job; from (a branch of the remote,
// templated) is passed to the edge when set.
func (GitSyncBase) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	params := map[string]any{}
	if from, ok := spec.Attrs["from"]; ok {
		params["from"] = from
	}
	return runEdgeJob(ctx, x, spec, "git.sync-base", params, "up-to-date", PortFailed)
}
