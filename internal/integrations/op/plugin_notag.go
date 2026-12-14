//go:build !op

// Package op is the op plugin: the 1Password secret store
// (op:<vault>/<item>/<field>). Without the op build tag it is a stub that
// only knows its name and rejects its config and refs.
package op

import (
	"errors"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "op"

// notBuilt is the reason the op store is missing from this build.
const notBuilt = "this orc was built without the op store: rebuild with -tags op"

type opPlugin struct{}

// Plugin returns the op plugin stub.
func Plugin() plugin.Plugin { return opPlugin{} }

func (opPlugin) Name() string { return Name }

// Offline names the store and says why it is missing.
func (opPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true, NotBuilt: notBuilt, Definitions: definitions()}
}

// Check always fails: plugins.op needs the op build tag.
func (opPlugin) Check(cfg plugin.Decoder, _ *secret.Checker) error {
	// decoded so that the contract sees the config struct of the definitions
	if cfg != nil {
		_ = cfg.Decode(&PluginConfig{})
	}
	return errors.New("config: plugins.op: " + notBuilt)
}

// Build always fails: plugins.op needs the op build tag.
func (opPlugin) Build(plugin.PluginDeps, plugin.Decoder) (plugin.Contribution, error) {
	return plugin.Contribution{}, errors.New("config: plugins.op: " + notBuilt)
}
