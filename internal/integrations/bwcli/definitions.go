package bwcli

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
			Path:    "plugins.bwcli",
			Summary: "The Bitwarden `bw` secret store of the control plane.",
			Struct:  PluginConfig{},
		}},
		Stores: []core.StoreDef{{
			Name:    Name,
			Summary: "Reads `bwcli:<item>/<field>` by running `bw` with a file that holds the master password.",
		}},
		Prose: prose("bwcli"),
	}
}
