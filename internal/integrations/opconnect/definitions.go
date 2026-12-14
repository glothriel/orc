package opconnect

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
			Path:    "plugins.opconnect",
			Summary: "The 1Password Connect secret store of the control plane.",
			Struct:  PluginConfig{},
		}},
		Stores: []core.StoreDef{{
			Name:    Name,
			Summary: "Reads `opconnect:<vault>/<item>/<field>` and `opconnect:<vault>/<item>/<section>/<field>` from a 1Password Connect server.",
		}},
		Prose: prose("opconnect"),
	}
}
