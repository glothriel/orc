package jira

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

const whereControlPlane = "control plane"

const issueKeyMeaning = "the issue, `ABC-1`; default: the key of the workflow run's `jira:KEY` subject"

func errorField() core.Field {
	return core.Field{Name: "error", Type: "string", Meaning: "why the node failed, when it did"}
}

func donePorts(done, failed string) []core.Port {
	return []core.Port{{Name: "done", When: done}, {Name: "failed", When: failed}}
}

// nodeDefs are the definitions of the five jira.* node types by type.
func nodeDefs() map[string]core.NodeDef {
	out := map[string]core.NodeDef{}
	for _, d := range nodeDefList() {
		out[d.Type] = d
	}
	return out
}

func nodeDefList() []core.NodeDef {
	return []core.NodeDef{
		{
			Type:    "jira.comment",
			Summary: "Writes a comment on a Jira issue, or updates the one this node run already wrote.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "issue", Kind: core.KindString, Templated: true, Default: "the workflow run's `jira:KEY` subject", Meaning: "the issue to comment on, `ABC-1`"},
				{Name: "body", Kind: core.KindString, Required: true, Templated: true, Meaning: "comment text"},
				{Name: "as", Kind: core.KindString, Templated: true, Meaning: "a role name; the comment starts with the banner `> **orc** · <as>`"},
			},
			Ports: donePorts("the comment is written", "the comment could not be written"),
			Outputs: []core.Field{
				{Name: "url", Type: "string", Meaning: "the comment URL"},
				{Name: "id", Type: "string", Meaning: "the comment id"},
				errorField(),
			},
			Prose: prose("jira.comment"),
		},
		{
			Type:    "jira.labels",
			Summary: "Adds and removes labels of a Jira issue.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "issue", Kind: core.KindString, Templated: true, Default: "the workflow run's `jira:KEY` subject", Meaning: issueKeyMeaning},
				{Name: "add", Kind: core.KindAny, Templated: true, Meaning: "at least one of `add`/`remove`: a label or a list of labels to add"},
				{Name: "remove", Kind: core.KindAny, Templated: true, Meaning: "at least one of `add`/`remove`: a label or a list of labels to remove; an entry ending in `*` removes every label with that prefix"},
			},
			Ports: donePorts("the labels are changed", "the issue is unknown or Jira refused"),
			Outputs: []core.Field{
				{Name: "labels", Type: "list", Meaning: "the labels of the issue after the change"},
				errorField(),
			},
			Prose: prose("jira.labels"),
		},
		{
			Type:    "jira.fields",
			Summary: "Sets fields of a Jira issue.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "issue", Kind: core.KindString, Templated: true, Default: "the workflow run's `jira:KEY` subject", Meaning: issueKeyMeaning},
				{Name: "fields", Kind: core.KindAny, Required: true, Templated: true, Meaning: "a map, not empty: field id, or field name unique on the issue, to its value"},
			},
			Ports: donePorts("the fields are set", "a field is unknown or ambiguous, or Jira refused"),
			Outputs: []core.Field{
				{Name: "fields", Type: "map", Meaning: "the values set"},
				errorField(),
			},
			Prose: prose("jira.fields"),
		},
		{
			Type:    "jira.issue",
			Summary: "Reads a Jira issue and its comments.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "issue", Kind: core.KindString, Templated: true, Default: "the workflow run's `jira:KEY` subject", Meaning: issueKeyMeaning},
				{Name: "fields", Kind: core.KindStringList, Templated: true, Meaning: "names or ids of more fields to return"},
			},
			Ports: donePorts("the issue is read", "the issue is unknown or outside `plugins.jira.jql`"),
			Outputs: []core.Field{
				{Name: "key", Type: "string", Meaning: "the issue key"},
				{Name: "summary", Type: "string", Meaning: "the summary"},
				{Name: "description", Type: "string", Meaning: "the description, as text"},
				{Name: "status", Type: "string", Meaning: "the status name"},
				{Name: "type", Type: "string", Meaning: "the issue type"},
				{Name: "priority", Type: "string", Meaning: "the priority"},
				{Name: "labels", Type: "list", Meaning: "the labels"},
				{Name: "components", Type: "list", Meaning: "the components"},
				{Name: "fix_versions", Type: "list", Meaning: "the fix versions"},
				{Name: "assignee", Type: "string", Meaning: "the assignee"},
				{Name: "reporter", Type: "string", Meaning: "the reporter"},
				{Name: "parent", Type: "string", Meaning: "the key of the parent"},
				{Name: "subtasks", Type: "list", Meaning: "the keys of the subtasks"},
				{Name: "links", Type: "list", Meaning: "the linked issues"},
				{Name: "created", Type: "string", Meaning: "when it was created"},
				{Name: "updated", Type: "string", Meaning: "when it was last updated"},
				{Name: "fields", Type: "map", Meaning: "the requested fields"},
				{Name: "comments", Type: "list", Meaning: "the first 100 comments, `{author, created, text, orc}`"},
				{Name: "comments_total", Type: "integer", Meaning: "the number of comments of the issue"},
				errorField(),
			},
			Prose: prose("jira.issue"),
		},
		{
			Type:    "jira.search",
			Summary: "Searches Jira issues within `plugins.jira.jql`.",
			Where:   whereControlPlane,
			Keys: []core.Key{
				{Name: "jql", Kind: core.KindString, Required: true, Templated: true, Meaning: "the JQL"},
				{Name: "order", Kind: core.KindString, Templated: true, Meaning: "`updated`, `created` or `key`"},
				{Name: "fields", Kind: core.KindStringList, Templated: true, Meaning: "ids of more fields to return"},
				{Name: "limit", Kind: core.KindAny, Templated: true, Default: "50", Meaning: "the most issues returned, 1 to 100"},
			},
			Ports: donePorts("the search ran", "the search failed"),
			Outputs: []core.Field{
				{Name: "issues", Type: "list", Meaning: "`{key, summary, status, labels, updated, fields}` of each issue, with the requested `fields`"},
				{Name: "truncated", Type: "bool", Meaning: "true when more issues match than `limit`"},
				errorField(),
			},
			Prose: prose("jira.search"),
		},
	}
}

func eventDefs() []core.EventDef {
	base := func(extra ...core.Field) []core.Field {
		return append([]core.Field{
			{Name: "issue", Type: "string", Meaning: "the issue key"},
			{Name: "summary", Type: "string", Meaning: "the issue summary"},
			{Name: "description", Type: "string", Meaning: "the issue description"},
		}, extra...)
	}
	label := core.Field{Name: "label", Type: "string", Meaning: "the label"}
	def := func(typ, summary string, data []core.Field) core.EventDef {
		return core.EventDef{Type: typ, Summary: summary, Data: data, Prose: prose("events/" + typ)}
	}
	return []core.EventDef{
		def(EventLabelAdded, "A label appears on an issue.", base(label)),
		def(EventLabelRemoved, "A label disappears from an issue.", base(label)),
		def(EventStatusChanged, "The status of an issue changes.", base(
			core.Field{Name: "from", Type: "string", Meaning: "the previous status name"},
			core.Field{Name: "to", Type: "string", Meaning: "the new status name"},
		)),
		def(EventCommentAdded, "A new comment on an issue.", base(
			core.Field{Name: "comment_id", Type: "string", Meaning: "the comment id"},
			core.Field{Name: "body", Type: "string", Meaning: "the comment text"},
		)),
	}
}

func definitions() core.Definitions {
	return core.Definitions{
		Nodes:  nodeDefList(),
		Events: eventDefs(),
		Tools: []core.ToolDef{
			{
				Name:    ReadTool,
				Summary: "Gives the agent the tools `jira_search`, `jira_get_issue` and `jira_get_comments`: it reads Jira issues, only within the scope the workflow author grants. Orc enforces the scope; the prompt does not.",
				Params:  readParamKeys(),
				Proxies: []string{ProxyName},
				Prose:   prose("jira.read.tool"),
			},
			{
				Name:    WriteTool,
				Summary: "Gives the agent tools that write to the Jira issues the workflow author names, and to no others. Each tool is offered only when its parameter asks for it.",
				Params:  writeParamKeys(),
				Proxies: []string{ProxyName},
				Prose:   prose("jira.write.tool"),
			},
		},
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.jira",
			Summary: "The Jira client, event source and proxy of the control plane.",
			Struct:  PluginConfig{},
		}},
		Proxies: []core.ProxyDef{{
			Name:    ProxyName,
			Summary: "The Jira REST API with the credentials of `plugins.jira`, for the requests the tools of `jira.read` and `jira.write` use: search, an issue's read and edit, its comments and its edit metadata.",
		}},
		Prose: prose("jira"),
	}
}
