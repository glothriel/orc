// Package opconnect is the opconnect plugin: the 1Password Connect secret
// store (opconnect:<vault>/<item>/<field>), over the Connect REST API.
package opconnect

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "opconnect"

// DefaultURL is where a Connect server listens by default.
const DefaultURL = "http://127.0.0.1:8080"

// PluginConfig is the plugins.opconnect section of orc.yaml.
type PluginConfig struct {
	// URL is the Connect server (default DefaultURL).
	URL string `yaml:"url" doc:"where the Connect server listens; default http://127.0.0.1:8080."`
	// Token is an env: ref to the Connect access token.
	Token string `yaml:"token" doc:"env: ref of the Connect access token. Required."`
	// CacheTTL is how long values are cached (default secret.DefaultTTL).
	CacheTTL string `yaml:"cache_ttl" doc:"how long vault ids, item ids and item bodies are cached, so that fields of one item share one fetch; a non-negative Go duration, default 1m."`
}

type connectPlugin struct{}

// Plugin returns the opconnect plugin.
func Plugin() plugin.Plugin { return connectPlugin{} }

func (connectPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (connectPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true, Definitions: definitions()}
}

func checkConfig(cfg plugin.Decoder) (PluginConfig, time.Duration, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return c, 0, err
	}
	if c.Token == "" {
		return c, 0, fmt.Errorf("config: plugins.opconnect.token is required")
	}
	if c.URL == "" {
		c.URL = DefaultURL
	}
	c.URL = strings.TrimRight(c.URL, "/")
	var ttl time.Duration
	if c.CacheTTL != "" {
		d, err := time.ParseDuration(c.CacheTTL)
		if err != nil || d < 0 {
			return c, 0, fmt.Errorf("config: plugins.opconnect.cache_ttl %q: want a duration such as 1m", c.CacheTTL)
		}
		ttl = d
	}
	return c, ttl, nil
}

// Check decodes the config strictly; the token must be an env: ref.
func (connectPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	c, _, err := checkConfig(cfg)
	if err != nil {
		return err
	}
	if err := refs.CheckEnv(c.Token); err != nil {
		return fmt.Errorf("config: plugins.opconnect.token: %w", err)
	}
	return nil
}

// Build contributes the store. The token is resolved on first use, never
// during Build, and nothing is called.
func (connectPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	c, ttl, err := checkConfig(cfg)
	if err != nil {
		return plugin.Contribution{}, err
	}
	token := func(ctx context.Context) (string, error) {
		if deps.Secrets == nil {
			return "", fmt.Errorf("opconnect token: no secret resolver")
		}
		tok, err := deps.Secrets.Resolve(ctx, c.Token)
		if err != nil {
			return "", fmt.Errorf("opconnect token: %w", err)
		}
		return tok, nil
	}
	clock := deps.Clock
	if clock == nil {
		clock = wallClock{}
	}
	effective := ttl
	if effective <= 0 {
		effective = secret.DefaultTTL
	}
	store := NewStore(c.URL, token, clock, effective, &http.Client{Timeout: 30 * time.Second})
	return plugin.Contribution{SecretStore: store, SecretTTL: ttl}, nil
}

// wallClock is the clock when the composition root gives none.
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
