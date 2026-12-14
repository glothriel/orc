// Package bwcli is the bwcli plugin: a secret store that execs the Bitwarden
// CLI with a master-password file, with refs bwcli:<item>/<field>.
package bwcli

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "bwcli"

// PluginConfig is the plugins.bwcli section of orc.yaml.
type PluginConfig struct {
	// PasswordFile is the absolute path of the file with the master password.
	PasswordFile string `yaml:"password_file" doc:"absolute path of the file with the master password, mode 0600. Required."`
	// ClientID and ClientSecret are env: refs to the API key.
	ClientID     string `yaml:"client_id" doc:"env: ref of the API key client id. Required."`
	ClientSecret string `yaml:"client_secret" doc:"env: ref of the API key client secret. Required."`
	// Server is the Bitwarden server URL (default: bw's own).
	Server string `yaml:"server" doc:"the Bitwarden server URL; unset: the default of bw."`
	// Binary is the bw executable (default bw).
	Binary string `yaml:"binary" doc:"the bw executable; default bw."`
	// CacheTTL is a Go duration (default secret.DefaultTTL).
	CacheTTL string `yaml:"cache_ttl" doc:"how long values are cached and how old the last sync may be, a Go duration; default 1m."`
}

type bwcliPlugin struct{}

// Plugin returns the bwcli plugin.
func Plugin() plugin.Plugin { return bwcliPlugin{} }

func (bwcliPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (bwcliPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true, Definitions: definitions()}
}

func checkConfig(dec plugin.Decoder, refs *secret.Checker) (PluginConfig, time.Duration, error) {
	var c PluginConfig
	if err := dec.Decode(&c); err != nil {
		return c, 0, err
	}
	if c.PasswordFile == "" {
		return c, 0, errors.New("config: plugins.bwcli.password_file is required")
	}
	if !filepath.IsAbs(c.PasswordFile) {
		return c, 0, fmt.Errorf("config: plugins.bwcli.password_file: %q is not an absolute path", c.PasswordFile)
	}
	for key, ref := range map[string]string{"client_id": c.ClientID, "client_secret": c.ClientSecret} {
		if ref == "" {
			return c, 0, fmt.Errorf("config: plugins.bwcli.%s is required", key)
		}
		if refs != nil {
			if err := refs.CheckEnv(ref); err != nil {
				return c, 0, fmt.Errorf("config: plugins.bwcli.%s: %w", key, err)
			}
		}
	}
	var ttl time.Duration
	if c.CacheTTL != "" {
		var err error
		if ttl, err = time.ParseDuration(c.CacheTTL); err != nil || ttl <= 0 {
			return c, 0, fmt.Errorf("config: plugins.bwcli.cache_ttl: %q is not a positive duration", c.CacheTTL)
		}
	}
	return c, ttl, nil
}

// Check decodes the config strictly; client_id and client_secret must be
// env: refs.
func (bwcliPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	_, _, err := checkConfig(dec, refs)
	return err
}

// Build contributes the store. Nothing runs here: login and unlock happen
// at first use.
func (bwcliPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	c, ttl, err := checkConfig(dec, secret.NewChecker(nil, nil))
	if err != nil {
		return plugin.Contribution{}, err
	}
	if deps.DataDir == "" {
		return plugin.Contribution{}, errors.New("config: plugins.bwcli needs a data directory")
	}
	if deps.Secrets == nil {
		return plugin.Contribution{}, errors.New("config: plugins.bwcli needs a secret resolver")
	}
	binary := c.Binary
	if binary == "" {
		binary = "bw"
	}
	st := newStore(StoreConfig{
		PasswordFile: c.PasswordFile, ClientIDRef: c.ClientID, ClientSecretRef: c.ClientSecret,
		Server: c.Server, AppDataDir: filepath.Join(deps.DataDir, "bwcli"), TTL: ttl,
	}, binary, deps.Secrets.Resolve, deps.Clock)
	return plugin.Contribution{SecretStore: st, SecretTTL: ttl}, nil
}
