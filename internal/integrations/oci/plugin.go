// Package oci is the oci plugin: registry bearer tokens for proxy prepare scripts (oci.token).
package oci

import (
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "oci"

// PluginConfig is the plugins.oci section of orc.yaml.
type PluginConfig struct{}

type ociPlugin struct{}

// Plugin returns the oci plugin.
func Plugin() plugin.Plugin { return ociPlugin{} }

func (ociPlugin) Name() string { return Name }

// Offline contributes nothing, without clients.
func (ociPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{}
}

// Check decodes the config strictly.
func (ociPlugin) Check(cfg plugin.Decoder, _ *secret.Checker) error {
	var c PluginConfig
	return cfg.Decode(&c)
}

// Build contributes oci.token.
func (ociPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return plugin.Contribution{}, err
	}
	return plugin.Contribution{
		ScriptFunctions: map[string]cp.ScriptFunc{"oci.token": cp.ScriptFunc(newTokens(deps.Clock, nil).Func())},
	}, nil
}
