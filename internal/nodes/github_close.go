package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// Close reasons of an issue.
const (
	closeNotPlanned = "not_planned"
	closeCompleted  = "completed"
)

// GitHubClose closes a pull request or an issue.
type GitHubClose struct{ closer Closer }

// NewGitHubClose returns the github.close node type.
func NewGitHubClose(closer Closer) *GitHubClose { return &GitHubClose{closer: closer} }

// Ports returns done and failed.
func (*GitHubClose) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks pr, comment and reason.
func (*GitHubClose) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "pr", kind: kindAny, required: true}, {name: "comment", kind: kindString}, {name: "reason", kind: kindString}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute closes pr (org/repo#N, or a number in the workspace repo) after
// posting comment; reason (default not_planned) applies to an issue only.
// A target that is already closed is left as it is.
func (n *GitHubClose) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, num, err := prTarget(attrs["pr"], str(ws, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	reason := first(str(attrs, "reason"), closeNotPlanned)
	if reason != closeNotPlanned && reason != closeCompleted {
		return core.Outcome{}, fmt.Errorf("node %s: reason %q: expected %s or %s", spec.ID, reason, closeNotPlanned, closeCompleted)
	}
	comment := str(attrs, "comment")
	out, err := effect(ctx, x, spec, "close", func(ctx context.Context) (any, error) {
		if err := n.closer.Close(ctx, repo, num, comment, reason); err != nil {
			return nil, fmt.Errorf("close %s#%d: %w", repo, num, err)
		}
		return map[string]any{}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
