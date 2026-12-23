package anthropic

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
			Path:    "plugins.anthropic",
			Summary: "The credential of the Anthropic API on the control plane.",
			Struct:  PluginConfig{},
		}},
		Proxies: []core.ProxyDef{{
			Name:    Name,
			Summary: "The Anthropic API with the credential of `plugins.anthropic`; the sandbox reaches `api.anthropic.com` through `HTTPS_PROXY` and gets a dummy `ANTHROPIC_API_KEY`. Takes no settings.",
		}},
		Prose: prose("anthropic"),
	}
}
