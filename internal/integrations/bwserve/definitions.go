package bwserve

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
			Path:    "plugins.bwserve",
			Summary: "The Bitwarden `bw serve` secret store of the control plane.",
			Struct:  PluginConfig{},
		}},
		Stores: []core.StoreDef{{
			Name:    Name,
			Summary: "Reads `bwserve:<item>/<field>` from `bw serve`, the local server of the Bitwarden CLI.",
		}},
		Prose: prose("bwserve"),
	}
}
