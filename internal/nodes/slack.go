package nodes

import (
	"context"
	"fmt"
	"strings"

	"orc/internal/core"
)

// SlackReply replies in a Slack thread, idempotently per node run.
type SlackReply struct{ comments Comments }

// NewSlackReply returns the slack.reply node type.
func NewSlackReply(comments Comments) *SlackReply { return &SlackReply{comments: comments} }

// Ports returns done and failed.
func (*SlackReply) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks thread, as and body.
func (*SlackReply) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "thread", kind: kindString}, {name: "as", kind: kindString}, {name: "body", kind: kindString, required: true}})
	return append(probs, noWorkspace(spec)...)
}

// Execute posts body into thread (<channel>:<thread ts>; default: the
// slack:<channel>:<thread ts> subject of the workflow run) with the role
// banner of as.
func (n *SlackReply) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	thread := strings.TrimPrefix(str(attrs, "thread"), "slack:")
	thread = first(thread, subjectID(x.WorkflowRun.Subject, "slack"))
	if thread == "" {
		return core.Outcome{}, fmt.Errorf("node %s: no thread (set thread or start the workflow run with a slack:<channel>:<ts> subject)", spec.ID)
	}
	body := str(attrs, "body")
	if as := str(attrs, "as"); as != "" {
		body = fmt.Sprintf("*orc* · %s\n\n%s", as, body)
	}
	return writeComment(ctx, x, spec, n.comments, thread, body)
}
