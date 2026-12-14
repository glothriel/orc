package webhook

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

func definitions() core.Definitions {
	return core.Definitions{
		Events: []core.EventDef{{
			Type:    EventReceived,
			Summary: "A JSON body posted to a webhook endpoint.",
			Data: []core.Field{
				{Name: "endpoint", Type: "string", Meaning: "the name of the endpoint the body was posted to"},
				{Name: "<key of the body>", Type: "any", Meaning: "every top-level key of the posted JSON object, with its value"},
			},
			Prose: prose("events/" + EventReceived),
		}},
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.webhook",
			Summary: "The endpoints of the webhook plugin on the control plane.",
			Struct:  PluginConfig{},
		}},
		Prose: prose("webhook"),
	}
}
