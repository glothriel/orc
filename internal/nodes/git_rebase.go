package nodes

import (
	"context"

	"orc/internal/core"
)

// GitRebase puts the workspace branch's own work on top of a branch of the
// remote as one commit (edge job). After a conflict, resolved in the
// working tree, the same node runs again and continues the rebase.
type GitRebase struct{}

// NewGitRebase returns the git.rebase node type.
func NewGitRebase() GitRebase { return GitRebase{} }

// Ports returns up-to-date, rebased, conflict and failed.
func (GitRebase) Ports(core.NodeSpec) []string {
	return []string{"up-to-date", "rebased", "conflict", PortFailed}
}

// Validate checks onto and message.
func (GitRebase) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, []attr{{name: "onto", kind: kindString, required: true}, {name: "message", kind: kindString, required: true}})
}

// Execute runs the git.rebase job with onto and message (templated).
func (GitRebase) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	params := map[string]any{"onto": spec.Attrs["onto"], "message": spec.Attrs["message"]}
	return runEdgeJob(ctx, x, spec, "git.rebase", params, "rebased", PortFailed)
}
