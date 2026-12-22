package feed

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
			Path:    "plugins.feed",
			Summary: "The RSS and Atom feeds of the plugin, by name.",
			Struct:  PluginConfig{},
		}},
		Nodes:  nodeDefList(),
		Events: eventDefs(),
		Prose:  prose("feed"),
	}
}
