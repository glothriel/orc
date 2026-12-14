package discord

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

// nodeDefs are the definitions of the discord.* node types by type.
func nodeDefs() map[string]core.NodeDef {
	out := map[string]core.NodeDef{}
	for _, d := range nodeDefList() {
		out[d.Type] = d
	}
	return out
}

func nodeDefList() []core.NodeDef {
	asKey := core.Key{Name: "as", Kind: core.KindString, Templated: true, Meaning: "a role name; the message starts with the banner `**orc** · <as>`"}
	return []core.NodeDef{
		{
			Type:    "discord.reply",
			Summary: "Posts a message into a Discord thread, at most once per node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "thread", Kind: core.KindString, Templated: true, Default: "the workflow run's `discord:` subject", Meaning: "the thread to post into, `<guild id>:<thread id>`; the `discord:` prefix is optional"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "message text (Discord Markdown)"},
				asKey,
			},
			Ports: donePorts("the message is posted", "the message could not be posted"),
			Outputs: []core.Field{
				{Name: "id", Type: "string", Meaning: "the first message"},
				{Name: "url", Type: "string", Meaning: "the link to the message"},
				errorField(),
			},
			Prose: prose("discord.reply"),
		},
		{
			Type:    "discord.create_thread",
			Summary: "Posts a message in a Discord channel and opens a thread on it, at most once per node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "channel", Kind: core.KindString, Required: true, Templated: true, Meaning: "the text channel to post into, an id; the bot must see it"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "message text (Discord Markdown)"},
				asKey,
			},
			Ports: donePorts("the thread is started", "the thread could not be started"),
			Outputs: []core.Field{
				{Name: "thread", Type: "string", Meaning: "`<guild id>:<thread id>`, the value of `thread` of `discord.reply`"},
				{Name: "id", Type: "string", Meaning: "the thread id"},
				{Name: "url", Type: "string", Meaning: "the link to the message"},
				errorField(),
			},
			Prose: prose("discord.create_thread"),
		},
		{
			Type:    "discord.react",
			Summary: "Swaps the emoji reactions of the bot on a Discord message in one node run.",
			Where:   "control plane",
			Keys: []core.Key{
				{Name: "message", Kind: core.KindString, Required: true, Templated: true, Meaning: "the message to react on, `<channel id>:<message id>` (a thread id is a channel id); no `discord:` prefix, no default from the subject"},
				{Name: "add", Kind: core.KindString, Templated: true, Meaning: "the emoji to add: a unicode emoji (`👀`) or `name:id` of a custom one; one of `add` and `remove` is required"},
				{Name: "remove", Kind: core.KindString, Templated: true, Meaning: "the emoji to remove, in the same format; one of `add` and `remove` is required, and literal ones must differ"},
			},
			Ports:   donePorts("the reactions are swapped", "the message, the emoji or a permission is missing"),
			Outputs: []core.Field{errorField()},
			Prose:   prose("discord.react"),
		},
	}
}

func eventDefs() []core.EventDef {
	base := []core.Field{
		{Name: "guild", Type: "string", Meaning: "the guild id"},
		{Name: "thread", Type: "string", Meaning: "the thread id"},
		{Name: "id", Type: "string", Meaning: "the message id"},
		{Name: "ts", Type: "string", Meaning: "the time of the message"},
		{Name: "text", Type: "string", Meaning: "the message text"},
		{Name: "user", Type: "string", Meaning: "the user id of the author"},
	}
	def := func(typ, summary string, data []core.Field) core.EventDef {
		return core.EventDef{Type: typ, Summary: summary, Data: data, Prose: prose("events/" + typ)}
	}
	return []core.EventDef{
		def(EventThreadStarted, "The first message mentioning the bot starts a thread.", append(append([]core.Field{}, base...),
			core.Field{Name: "history", Type: "list", Meaning: "the messages before the starting one: `{ts, user, text, bot}`"})),
		def(EventThreadMessageAdded, "A message in a thread.", base),
	}
}

func definitions() core.Definitions {
	return core.Definitions{
		Nodes:  nodeDefList(),
		Events: eventDefs(),
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.discord",
			Summary: "The Discord client, event source and nodes of the control plane.",
			Struct:  PluginConfig{},
		}},
		Prose: prose("discord"),
	}
}
