// Package bw is the bw plugin: the Bitwarden Secrets Manager secret store (bw:<secret id>).
package bw

import (
	"context"
	"fmt"
	"sync"
	"time"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "bw"

// PluginConfig is the plugins.bw section of orc.yaml.
type PluginConfig struct {
	// AccessToken is an env: ref to the machine account access token.
	AccessToken string `yaml:"access_token"`
	// APIURL and IdentityURL default to the US cloud.
	APIURL      string `yaml:"api_url"`
	IdentityURL string `yaml:"identity_url"`
	// CacheTTL is a Go duration (default secret.DefaultTTL).
	CacheTTL string `yaml:"cache_ttl"`
}

type bwPlugin struct{}

// Plugin returns the bw plugin.
func Plugin() plugin.Plugin { return bwPlugin{} }

func (bwPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (bwPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true}
}

func checkConfig(dec plugin.Decoder) (PluginConfig, time.Duration, error) {
	var c PluginConfig
	if err := dec.Decode(&c); err != nil {
		return c, 0, err
	}
	if c.AccessToken == "" {
		return c, 0, fmt.Errorf("config: plugins.bw.access_token is required")
	}
	if _, err := secret.ParseEnv(c.AccessToken); err != nil {
		return c, 0, fmt.Errorf("config: plugins.bw.access_token: %w", err)
	}
	var ttl time.Duration
	if c.CacheTTL != "" {
		var err error
		if ttl, err = time.ParseDuration(c.CacheTTL); err != nil || ttl <= 0 {
			return c, 0, fmt.Errorf("config: plugins.bw.cache_ttl: %q is not a positive duration", c.CacheTTL)
		}
	}
	return c, ttl, nil
}

// Check decodes the config strictly and checks the token ref.
func (bwPlugin) Check(dec plugin.Decoder, _ *secret.Checker) error {
	_, _, err := checkConfig(dec)
	return err
}

// getter reads one secret by id.
type getter interface {
	Get(ctx context.Context, id string) (string, error)
}

// store creates its client on first use, so a missing token or an
// unreachable server cannot stop the control plane from starting.
type store struct {
	mu     sync.Mutex
	client getter
	make   func(ctx context.Context) (getter, error)
}

func (s *store) Get(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	if s.client == nil {
		c, err := s.make(ctx)
		if err != nil {
			s.mu.Unlock()
			return "", err
		}
		s.client = c
	}
	c := s.client
	s.mu.Unlock()
	return c.Get(ctx, id)
}

// Build contributes the bw store.
func (bwPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	c, ttl, err := checkConfig(dec)
	if err != nil {
		return plugin.Contribution{}, err
	}
	s := &store{make: func(ctx context.Context) (getter, error) {
		token, err := deps.Secrets.Resolve(ctx, c.AccessToken)
		if err != nil {
			return nil, fmt.Errorf("bw: access_token: %w", err)
		}
		return New(token, c.IdentityURL, c.APIURL)
	}}
	return plugin.Contribution{SecretStore: s, SecretTTL: ttl}, nil
}
