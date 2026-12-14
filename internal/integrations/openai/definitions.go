package openai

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
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.openai",
			Summary: "The credential of the OpenAI API on the control plane.",
			Struct:  PluginConfig{},
		}},
		Proxies: []core.ProxyDef{{
			Name:    Name,
			Summary: "The OpenAI API with the key of `plugins.openai`; the sandbox gets `OPENAI_BASE_URL` (the gateway plus `/v1`) and `OPENAI_API_KEY` (the job's token). Takes no settings.",
		}},
		Prose: prose("openai"),
	}
}
