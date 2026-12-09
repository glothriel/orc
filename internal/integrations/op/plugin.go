//go:build op

// Package op is the op plugin: the 1Password secret store (op:<vault>/<item>/<field>).
package op

import (
	"context"
	"fmt"
	"time"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "op"

// PluginConfig is the plugins.op section of orc.yaml.
type PluginConfig struct {
	// Token is an env: ref to the service account token.
	Token string `yaml:"token"`
	// CacheTTL is how long values are cached (default secret.DefaultTTL).
	CacheTTL string `yaml:"cache_ttl"`
}

type opPlugin struct{}

// Plugin returns the op plugin.
func Plugin() plugin.Plugin { return opPlugin{} }

func (opPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (opPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true}
}

func checkConfig(cfg plugin.Decoder) (PluginConfig, time.Duration, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return c, 0, err
	}
	if c.Token == "" {
		return c, 0, fmt.Errorf("config: plugins.op.token is required")
	}
	var ttl time.Duration
	if c.CacheTTL != "" {
		d, err := time.ParseDuration(c.CacheTTL)
		if err != nil || d < 0 {
			return c, 0, fmt.Errorf("config: plugins.op.cache_ttl %q: want a duration such as 1m", c.CacheTTL)
		}
		ttl = d
	}
	return c, ttl, nil
}

// Check decodes the config strictly; the token must be an env: ref.
func (opPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	c, _, err := checkConfig(cfg)
	if err != nil {
		return err
	}
	if err := refs.CheckEnv(c.Token); err != nil {
		return fmt.Errorf("config: plugins.op.token: %w", err)
	}
	return nil
}

// Build contributes the store. The client is created on first use, with the
// token resolved then, never during Build.
func (opPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	c, ttl, err := checkConfig(cfg)
	if err != nil {
		return plugin.Contribution{}, err
	}
	newClient := func(ctx context.Context) (Client, error) {
		if deps.Secrets == nil {
			return nil, fmt.Errorf("op token: no secret resolver")
		}
		tok, err := deps.Secrets.Resolve(ctx, c.Token)
		if err != nil {
			return nil, fmt.Errorf("op token: %w", err)
		}
		return sdkClient(ctx, tok)
	}
	return plugin.Contribution{SecretStore: NewStore(newClient), SecretTTL: ttl}, nil
}
