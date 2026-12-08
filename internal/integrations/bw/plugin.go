// Package bw is the bw plugin: the Bitwarden Secrets Manager secret store (bw:<secret id>).
package bw

import (
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "bw"

// PluginConfig is the plugins.bw section of orc.yaml.
type PluginConfig struct{}

type bwPlugin struct{}

// Plugin returns the bw plugin.
func Plugin() plugin.Plugin { return bwPlugin{} }

func (bwPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (bwPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true}
}

// Check decodes the config strictly.
func (bwPlugin) Check(cfg plugin.Decoder, _ *secret.Checker) error {
	var c PluginConfig
	return cfg.Decode(&c)
}

// Build contributes nothing yet.
func (bwPlugin) Build(_ plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return plugin.Contribution{}, err
	}
	return plugin.Contribution{}, nil
}
