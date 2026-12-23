// Package openai is the openai plugin: the proxy openai, through
// which a sandbox reaches the OpenAI API with the control plane's
// credential.
package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name and the name of its proxy.
const Name = "openai"

// Upstream is the API the proxy reaches.
const Upstream = "https://api.openai.com"

// PluginConfig is the plugins.openai section.
type PluginConfig struct {
	// APIKey is a secret ref.
	APIKey string `yaml:"api_key" doc:"ref of the API key. Required."`
}

type openaiPlugin struct{}

// Plugin returns the openai plugin.
func Plugin() plugin.Plugin { return openaiPlugin{} }

func (openaiPlugin) Name() string { return Name }

// Offline names the proxy.
func (openaiPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{ProxyNames: []string{Name}, Definitions: definitions()}
}

func checkConfig(dec plugin.Decoder) (PluginConfig, error) {
	var c PluginConfig
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if c.APIKey == "" {
		return c, fmt.Errorf("config: plugins.openai.api_key is required")
	}
	return c, nil
}

// Check decodes the config and checks its refs.
func (openaiPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	c, err := checkConfig(dec)
	if err != nil {
		return err
	}
	if err := refs.Check(c.APIKey); err != nil {
		return fmt.Errorf("config: plugins.openai.api_key: %w", err)
	}
	return nil
}

// Build contributes the proxy; the ref resolves at use.
func (openaiPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	c, err := checkConfig(dec)
	if err != nil {
		return plugin.Contribution{}, err
	}
	up, err := url.Parse(Upstream)
	if err != nil {
		return plugin.Contribution{}, fmt.Errorf("%s: upstream: %w", Name, err)
	}
	return plugin.Contribution{
		Proxies: map[string]cp.Proxy{Name: &proxy{upstream: up, cfg: c, secrets: deps.Secrets}},
	}, nil
}

type proxy struct {
	upstream *url.URL
	cfg      PluginConfig
	secrets  *secret.Resolver
}

var _ cp.Proxy = (*proxy)(nil)

// Prepare replaces the job's token with the credential and points the
// request at the API. A secret that does not resolve is a script failure.
func (p *proxy) Prepare(ctx context.Context, _ string, _ core.JobGrant, req *http.Request) error {
	if p.secrets == nil {
		return fmt.Errorf("proxy %s: %w: no secret resolver", Name, cp.ErrScript)
	}
	v, err := p.secrets.Resolve(ctx, p.cfg.APIKey)
	if err != nil {
		return fmt.Errorf("proxy %s: %w: api_key: %w", Name, cp.ErrScript, err)
	}
	for _, h := range []string{"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization"} {
		req.Header.Del(h)
	}
	req.Header.Set("Authorization", "Bearer "+v)
	req.URL.Scheme, req.URL.Host = p.upstream.Scheme, p.upstream.Host
	req.Host = p.upstream.Host
	return nil
}

// dummyKey is the key a sandbox gets: the tools need one, the proxy replaces it.
const dummyKey = "orc-sandbox"

// SandboxProxies is the sandbox side: the host the proxy claims and a dummy
// key; the entrance sends the requests to the proxy.
func (openaiPlugin) SandboxProxies(plugin.Decoder) ([]plugin.SandboxProxy, error) {
	return []plugin.SandboxProxy{{Name: Name, Hosts: []string{"api.openai.com"}, Env: func(string, string) (map[string]string, error) {
		return map[string]string{"OPENAI_API_KEY": dummyKey}, nil
	}}}, nil
}

// CheckAccess accepts only empty settings for the openai proxy.
func (openaiPlugin) CheckAccess(_ plugin.Decoder, name string, settings map[string]any) error {
	if name != Name {
		return fmt.Errorf("openai: no proxy %q", name)
	}
	if len(settings) > 0 {
		return fmt.Errorf("openai: the proxy takes no settings")
	}
	return nil
}
