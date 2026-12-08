// Package op is the op plugin: the 1Password secret store (op:<vault>/<item>/<field>).
package op

import (
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "op"

// PluginConfig is the plugins.op section of orc.yaml.
type PluginConfig struct{}

type opPlugin struct{}

// Plugin returns the op plugin.
func Plugin() plugin.Plugin { return opPlugin{} }

func (opPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (opPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true}
}

// Check decodes the config strictly.
func (opPlugin) Check(cfg plugin.Decoder, _ *secret.Checker) error {
	var c PluginConfig
	return cfg.Decode(&c)
}

// Build contributes nothing yet.
func (opPlugin) Build(_ plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return plugin.Contribution{}, err
	}
	return plugin.Contribution{}, nil
}
