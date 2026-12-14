package slack

import (
	"embed"

	"orc/internal/core"
)

//go:embed doc
var docFS embed.FS

// prose returns the embedded markdown of doc/<name>.md.
func prose(name string) func() string {
	return func() string {
		b, err := docFS.ReadFile("doc/" + name + ".md")
		if err != nil {
			panic(err)
		}
		return string(b)
	}
}

func errorField() core.Field {
	return core.Field{Name: "error", Type: "string", Meaning: "why the node failed, when it did"}
}

func donePorts(done, failed string) []core.Port {
	return []core.Port{{Name: "done", When: done}, {Name: "failed", When: failed}}
}

// nodeDefs are the definitions of the slack.* node types by type.
func nodeDefs() map[string]core.NodeDef {
	out := map[string]core.NodeDef{}
	for _, d := range nodeDefList() {
		out[d.Type] = d
	}
	return out
}

func nodeDefList() []core.NodeDef {
	asKey := core.Key{Name: "as", Kind: core.KindString, Templated: true, Meaning: "a role name; the message starts with the banner `*orc* · <as>`"}
	return []core.NodeDef{
		{
			Type:    "slack.reply",
			Summary: "Posts a message into a Slack thread, at most once per node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "thread", Kind: core.KindString, Templated: true, Default: "the workflow run's `slack:` subject", Meaning: "the thread to post into, `<channel id>:<thread ts>`; the `slack:` prefix is optional"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "message text (Slack mrkdwn, not converted from Markdown)"},
				asKey,
			},
			Ports: donePorts("the message is posted", "the message could not be posted"),
			Outputs: []core.Field{
				{Name: "id", Type: "string", Meaning: "the message ts"},
				{Name: "url", Type: "string", Meaning: "the link to the thread"},
				errorField(),
			},
			Prose: prose("slack.reply"),
		},
		{
			Type:    "slack.create_thread",
			Summary: "Posts a message as the first message of a new Slack thread in a channel, at most once per node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "channel", Kind: core.KindString, Required: true, Templated: true, Meaning: "the channel to post into, an id; the bot must be a member"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "message text (Slack mrkdwn, not converted from Markdown)"},
				asKey,
			},
			Ports: donePorts("the thread is started", "the thread could not be started"),
			Outputs: []core.Field{
				{Name: "thread", Type: "string", Meaning: "`<channel id>:<thread ts>`, the value of `thread` of `slack.reply`"},
				{Name: "id", Type: "string", Meaning: "the thread ts"},
				{Name: "url", Type: "string", Meaning: "the link to the thread"},
				errorField(),
			},
			Prose: prose("slack.create_thread"),
		},
		{
			Type:    "slack.react",
			Summary: "Swaps the emoji reactions of the bot on a Slack message in one node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "message", Kind: core.KindString, Required: true, Templated: true, Meaning: "the message to react on, `<channel id>:<message ts>`; no `slack:` prefix, no default from the subject"},
				{Name: "add", Kind: core.KindString, Templated: true, Meaning: "the emoji to add: the short name without colons (`eyes`; surrounding colons are tolerated); one of `add` and `remove` is required"},
				{Name: "remove", Kind: core.KindString, Templated: true, Meaning: "the emoji to remove, in the same format; one of `add` and `remove` is required, and literal ones must differ"},
			},
			Ports:   donePorts("the reactions are swapped", "the message, the emoji or a permission is missing"),
			Outputs: []core.Field{errorField()},
			Prose:   prose("slack.react"),
		},
	}
}

func eventDefs() []core.EventDef {
	base := []core.Field{
		{Name: "channel", Type: "string", Meaning: "the channel id"},
		{Name: "thread_ts", Type: "string", Meaning: "the thread ts"},
		{Name: "ts", Type: "string", Meaning: "the ts of the message"},
		{Name: "text", Type: "string", Meaning: "the message text"},
		{Name: "user", Type: "string", Meaning: "the user id of the author"},
		{Name: "email", Type: "string", Meaning: "the e-mail of the author, empty when it cannot be resolved"},
	}
	def := func(typ, summary string, data []core.Field) core.EventDef {
		return core.EventDef{Type: typ, Summary: summary, Data: data, Prose: prose("events/" + typ)}
	}
	return []core.EventDef{
		def(EventThreadStarted, "The first message mentioning the bot starts a thread.", append(append([]core.Field{}, base...),
			core.Field{Name: "history", Type: "list", Meaning: "the messages before the starting one, empty for a top-level ping: `{ts, user, email, text, bot}`"})),
		def(EventThreadMessageAdded, "A message in a thread.", base),
	}
}

func definitions() core.Definitions {
	return core.Definitions{
		Nodes:  nodeDefList(),
		Events: eventDefs(),
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.slack",
			Summary: "The Slack client, event source and nodes of the control plane.",
			Struct:  PluginConfig{},
		}},
		Prose: prose("slack"),
	}
}
