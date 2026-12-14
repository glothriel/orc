package nodes

import (
	"context"
	"fmt"
	"strings"

	"orc/internal/core"
)

// DiscordReply replies in a Discord thread, idempotently per node run.
type DiscordReply struct {
	def      core.NodeDef
	comments Comments
}

// NewDiscordReply returns the discord.reply node type.
func NewDiscordReply(def core.NodeDef, comments Comments) *DiscordReply {
	return &DiscordReply{def: def, comments: comments}
}

// Ports returns the declared ports.
func (n *DiscordReply) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks thread, as and body.
func (n *DiscordReply) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute posts body into thread (<guild>:<thread>; default: the
// discord:<guild>:<thread> subject of the workflow run) with the role banner
// of as.
func (n *DiscordReply) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	thread := strings.TrimPrefix(str(attrs, "thread"), "discord:")
	thread = first(thread, subjectID(x.WorkflowRun.Subject, "discord"))
	if thread == "" {
		return core.Outcome{}, fmt.Errorf("node %s: no thread (set thread or start the workflow run with a discord:<guild>:<thread> subject)", spec.ID)
	}
	return writeComment(ctx, x, spec, n.comments, thread, discordBanner(str(attrs, "as"), str(attrs, "body")))
}

// DiscordCreateThread starts a Discord thread in a channel, idempotently per
// node run.
type DiscordCreateThread struct {
	def     core.NodeDef
	threads Comments
}

// NewDiscordCreateThread returns the discord.create_thread node type.
func NewDiscordCreateThread(def core.NodeDef, threads Comments) *DiscordCreateThread {
	return &DiscordCreateThread{def: def, threads: threads}
}

// Ports returns the declared ports.
func (n *DiscordCreateThread) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks channel, as and body.
func (n *DiscordCreateThread) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute posts body as the first message of a new thread in channel (an
// id) with the role banner of as. The output thread is
// <guild id>:<thread id>, the value of the thread key of discord.reply; id is
// the thread id.
func (n *DiscordCreateThread) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	channel := str(attrs, "channel")
	if channel == "" {
		return core.Outcome{}, fmt.Errorf("node %s: channel is empty", spec.ID)
	}
	out, err := writeComment(ctx, x, spec, n.threads, channel, discordBanner(str(attrs, "as"), str(attrs, "body")))
	if err != nil {
		return core.Outcome{}, err
	}
	if out.Output != nil {
		key := str(out.Output, "id")
		out.Output["thread"] = key
		if _, thread, ok := strings.Cut(key, ":"); ok {
			out.Output["id"] = thread
		}
	}
	return out, nil
}

// discordBanner prefixes a message body with the role it is posted as, in
// Discord markdown.
func discordBanner(as, body string) string {
	if as == "" {
		return body
	}
	return fmt.Sprintf("**orc** · %s\n\n%s", as, body)
}

// DiscordReact swaps emoji reactions on a Discord message.
type DiscordReact struct {
	def       core.NodeDef
	reactions Reactions
}

// NewDiscordReact returns the discord.react node type.
func NewDiscordReact(def core.NodeDef, reactions Reactions) *DiscordReact {
	return &DiscordReact{def: def, reactions: reactions}
}

// Ports returns the declared ports.
func (n *DiscordReact) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks message, add and remove: one of add and remove is
// required, and literal ones must differ.
func (n *DiscordReact) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	return validateReact(spec, n.def.Keys, strings.TrimSpace)
}

// Execute removes remove, then adds add on message
// (<channel id>:<message id>); an emoji is unicode or name:id.
func (n *DiscordReact) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	return executeReact(ctx, x, spec, n.reactions, strings.TrimSpace)
}
