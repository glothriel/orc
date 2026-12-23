package oci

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
		Events: eventDefs(),
		Configs: []core.ConfigDef{{
			File:    "orc.yaml",
			Path:    "plugins.oci",
			Summary: "The registries of the plugin, with the repositories to watch: a mapping with credentials on the control plane, a list of names on the worker.",
			Struct:  PluginConfig{},
		}},
		Functions: []core.FunctionDef{{
			Name:    "oci.token",
			Summary: "Fetches a bearer token for one repository of a registry (cached); for the `prepare` script of a proxy.",
			Args: []core.Field{
				{Name: "realm", Type: "string", Meaning: "the token realm of the registry's `WWW-Authenticate` challenge"},
				{Name: "service", Type: "string", Meaning: "the service of the challenge"},
				{Name: "path", Type: "string", Meaning: "the request path, `req.path`; the token is for the repository it names"},
				{Name: "username", Type: "string", Meaning: "the user name, usually `secret(...)`"},
				{Name: "password", Type: "string", Meaning: "the password or access token, usually `secret(...)`"},
			},
			Returns: "string",
		}},
		Prose:       prose("oci"),
		PluginSetup: prose("plugin_setup"),
	}
}

// proxyDef defines the proxy of one registry of the config.
func proxyDef(registry string) core.ProxyDef {
	return core.ProxyDef{
		Name:    ProxyName(registry),
		Summary: "The registry `" + registry + "` of `plugins.oci.registries`, read-only (`GET` and `HEAD`); takes no settings.",
	}
}

func eventDefs() []core.EventDef {
	return []core.EventDef{{
		Type:    EventTagged,
		Summary: "A watched repository of an OCI registry gets a tag, or a tag moves to a new digest.",
		Data: []core.Field{
			{Name: "registry", Type: "string", Meaning: "the name of the registry in `plugins.oci.registries`"},
			{Name: "repository", Type: "string", Meaning: "the repository, for example `team/app`"},
			{Name: "tag", Type: "string", Meaning: "the tag"},
			{Name: "digest", Type: "string", Meaning: "the digest of the tag's manifest"},
			{Name: "media_type", Type: "string", Meaning: "the media type of the manifest"},
			{Name: "previous_digest", Type: "string", Meaning: "the digest the tag had before; only when a tag moved"},
		},
		Prose: prose("events/" + EventTagged),
	}}
}
