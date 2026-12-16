package main

import (
	_ "embed"

	"orc/internal/core"
	"orc/internal/events"
	"orc/internal/nodes"
)

//go:embed doc/events.md
var eventsProse string

//go:embed doc/chat.feedback.md
var chatFeedbackProse string

//go:embed doc/async.finished.md
var asyncFinishedProse string

//go:embed doc/cron.fired.md
var cronFiredProse string

//go:embed doc/env.md
var envProse string

//go:embed doc/core.md
var coreProse string

//go:embed doc/orc.yaml.md
var orcYAMLProse string

//go:embed doc/worker.yaml.md
var workerYAMLProse string

func text(s string) func() string { return func() string { return s } }

// coreDefinitions is what the core defines, the entry `core` of the dump: the
// nodes, the events of the control plane itself, the config of the control
// plane and the worker, and the built-in secret store.
func coreDefinitions() core.Definitions {
	defs := nodes.CoreDefinitions()
	defs.Prose = text(coreProse)
	defs.EventsProse = text(eventsProse)
	defs.Events = []core.EventDef{
		{
			Type:    core.EventAsyncFinished,
			Summary: "An async child workflow run ended, for its parent workflow run.",
			Data: []core.Field{
				{Name: "status", Type: "string", Meaning: "the child's workflow run status: success, failed, terminated or interrupted"},
				{Name: "output", Type: "object", Meaning: "the child's output; for an inline node the output of the inner node"},
				{Name: "error", Type: "string", Meaning: "why the child ended failed, empty otherwise"},
				{Name: "workflow_run_id", Type: "string", Meaning: "the id of the child workflow run"},
				{Name: "node", Type: "string", Meaning: "the async node that started it"},
				{Name: "node_run", Type: "integer", Meaning: "the number of the node run of the async node"},
			},
			Prose: text(asyncFinishedProse),
		},
		{
			Type:    core.ChatFeedbackEvent,
			Summary: "A human's feedback, agreed with the agent of a side chat, for one workflow run.",
			Data: []core.Field{
				{Name: "text", Type: "string", Meaning: "the feedback"},
				{Name: "chat_id", Type: "string", Meaning: "the chat it came from"},
				{Name: "node", Type: "string", Meaning: "the node the chat is about"},
				{Name: "number", Type: "integer", Meaning: "the number of the node run the chat is about"},
			},
			Prose: text(chatFeedbackProse),
		},
		{
			Type:    events.CronEventType,
			Summary: "The fire of a cron trigger: the shape of input.event, not an event a workflow can wait for.",
			Data:    []core.Field{{Name: "scheduled_at", Type: "string", Meaning: "the fire time, RFC 3339 in UTC"}},
			Prose:   text(cronFiredProse),
		},
	}
	defs.Configs = []core.ConfigDef{
		{File: "orc.yaml", Summary: "The config of the control plane.", Struct: cpConfig{}, Prose: text(orcYAMLProse)},
		{File: "worker.yaml", Summary: "The config of a worker.", Struct: workerConfig{}, Prose: text(workerYAMLProse)},
	}
	defs.Stores = []core.StoreDef{
		{Name: "env", Summary: "The value of an environment variable of the process that reads the ref; built in.", Prose: text(envProse)},
	}
	return defs
}
