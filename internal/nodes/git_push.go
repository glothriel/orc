package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitPush commits what is left in the workspace and pushes (edge job).
type GitPush struct{}

// NewGitPush returns the git.push node type.
func NewGitPush() GitPush { return GitPush{} }

// Ports returns done and failed.
func (GitPush) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks message and force.
func (GitPush) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return checkAttrs(spec, []attr{{name: "message", kind: kindString}, {name: "force", kind: kindBool}})
}

// Execute runs the git.push job; the commit message defaults to
// <node>#<number>; force pushes with lease (a branch rewritten by
// git.rebase).
func (GitPush) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	msg, ok := spec.Attrs["message"]
	if !ok {
		msg = fmt.Sprintf("%s#%d", x.Node, x.Number)
	}
	force, _ := spec.Attrs["force"].(bool)
	return runEdgeJob(ctx, x, spec, "git.push", map[string]any{"message": msg, "force": force}, PortDone, PortFailed)
}
