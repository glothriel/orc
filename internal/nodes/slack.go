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
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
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
	return writeComment(ctx, x, spec, n.comments, thread, slackBanner(str(attrs, "as"), str(attrs, "body")))
}

// SlackCreateThread starts a Slack thread in a channel, idempotently per
// node run.
type SlackCreateThread struct{ threads Comments }

// NewSlackCreateThread returns the slack.create_thread node type.
func NewSlackCreateThread(threads Comments) *SlackCreateThread {
	return &SlackCreateThread{threads: threads}
}

// Ports returns done and failed.
func (*SlackCreateThread) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks channel, as and body.
func (*SlackCreateThread) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "channel", kind: kindString, required: true}, {name: "as", kind: kindString}, {name: "body", kind: kindString, required: true}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute posts body as the first message of a new thread in channel (an
// id) with the role banner of as. The output thread is
// <channel id>:<thread ts>, the value of the thread key of slack.reply.
func (n *SlackCreateThread) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	channel := str(attrs, "channel")
	if channel == "" {
		return core.Outcome{}, fmt.Errorf("node %s: channel is empty", spec.ID)
	}
	out, err := writeComment(ctx, x, spec, n.threads, channel, slackBanner(str(attrs, "as"), str(attrs, "body")))
	if err != nil {
		return core.Outcome{}, err
	}
	if out.Output != nil {
		out.Output["thread"] = channel + ":" + str(out.Output, "id")
	}
	return out, nil
}

// slackBanner prefixes a message body with the role it is posted as, in
// Slack mrkdwn.
func slackBanner(as, body string) string {
	if as == "" {
		return body
	}
	return fmt.Sprintf("*orc* · %s\n\n%s", as, body)
}
