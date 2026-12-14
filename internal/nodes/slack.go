package nodes

import (
	"context"
	"fmt"
	"strings"

	"orc/internal/core"
)

// SlackReply replies in a Slack thread, idempotently per node run.
type SlackReply struct {
	def      core.NodeDef
	comments Comments
}

// NewSlackReply returns the slack.reply node type.
func NewSlackReply(def core.NodeDef, comments Comments) *SlackReply {
	return &SlackReply{def: def, comments: comments}
}

// Ports returns the declared ports.
func (n *SlackReply) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks thread, as and body.
func (n *SlackReply) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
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
type SlackCreateThread struct {
	def     core.NodeDef
	threads Comments
}

// NewSlackCreateThread returns the slack.create_thread node type.
func NewSlackCreateThread(def core.NodeDef, threads Comments) *SlackCreateThread {
	return &SlackCreateThread{def: def, threads: threads}
}

// Ports returns the declared ports.
func (n *SlackCreateThread) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks channel, as and body.
func (n *SlackCreateThread) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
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

// SlackReact swaps emoji reactions on a Slack message.
type SlackReact struct {
	def       core.NodeDef
	reactions Reactions
}

// NewSlackReact returns the slack.react node type.
func NewSlackReact(def core.NodeDef, reactions Reactions) *SlackReact {
	return &SlackReact{def: def, reactions: reactions}
}

// Ports returns the declared ports.
func (n *SlackReact) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks message, add and remove: one of add and remove is
// required, and literal ones must differ.
func (n *SlackReact) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return validateReact(spec, n.def.Keys, slackEmoji)
}

// slackEmoji strips the colons around a Slack emoji short name.
func slackEmoji(s string) string { return strings.Trim(strings.TrimSpace(s), ":") }

// Execute removes remove, then adds add on message
// (<channel id>:<message ts>).
func (n *SlackReact) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	return executeReact(ctx, x, spec, n.reactions, slackEmoji)
}

// validateReact checks the keys of a react node; norm brings an emoji to
// its canonical form for the comparison.
func validateReact(spec core.NodeSpec, keys []core.Key, norm func(string) string) []core.Problem {
	probs := checkAttrs(spec, keys)
	add, hasAdd := spec.Attrs["add"].(string)
	remove, hasRemove := spec.Attrs["remove"].(string)
	_, addSet := spec.Attrs["add"]
	_, removeSet := spec.Attrs["remove"]
	if !addSet && !removeSet {
		probs = append(probs, problem(spec, "", "at least one of add and remove is required"))
	}
	if hasAdd && hasRemove && !strings.Contains(add, "{{") && !strings.Contains(remove, "{{") &&
		norm(add) != "" && norm(add) == norm(remove) {
		probs = append(probs, problem(spec, "remove", "add and remove must differ"))
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// executeReact runs the one effect of a react node: remove, then add.
func executeReact(ctx context.Context, x core.ExecContext, spec core.NodeSpec, reactions Reactions, norm func(string) string) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	message, add, remove := str(attrs, "message"), norm(str(attrs, "add")), norm(str(attrs, "remove"))
	if message == "" {
		return core.Outcome{}, fmt.Errorf("node %s: message is empty", spec.ID)
	}
	if add == "" && remove == "" {
		return core.Outcome{}, fmt.Errorf("node %s: add and remove are both empty", spec.ID)
	}
	if add == remove {
		return core.Outcome{}, fmt.Errorf("node %s: add and remove are equal", spec.ID)
	}
	out, err := effect(ctx, x, spec, "react", func(ctx context.Context) (any, error) {
		if err := reactions.React(ctx, message, remove, add); err != nil {
			return nil, fmt.Errorf("react on %s: %w", message, err)
		}
		return map[string]any{}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
