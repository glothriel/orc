package op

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

// PluginConfig is the plugins.op section of orc.yaml.
type PluginConfig struct {
	// Token is an env: ref to the service account token.
	Token string `yaml:"token" doc:"env: ref of the service account token. Required."`
	// CacheTTL is how long values are cached (default secret.DefaultTTL).
	CacheTTL string `yaml:"cache_ttl" doc:"how long values are cached, a Go duration; default 1m."`
}

func definitions() core.Definitions {
	return core.Definitions{
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.op",
			Summary: "The 1Password SDK secret store of the control plane; only in a build with `-tags op`.",
			Struct:  PluginConfig{},
		}},
		Stores: []core.StoreDef{{
			Name:    Name,
			Summary: "Reads `op:<vault>/<item>/<field>` through the 1Password SDK with a service account; only in a build with `-tags op`.",
		}},
		Prose: prose("op"),
	}
}
