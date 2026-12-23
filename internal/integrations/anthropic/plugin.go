// Package anthropic is the anthropic plugin: the proxy anthropic, through
// which a sandbox reaches the Anthropic API with the control plane's
// credential.
package anthropic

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
const Name = "anthropic"

// Upstream is the API the proxy reaches.
const Upstream = "https://api.anthropic.com"

// PluginConfig is the plugins.anthropic section: exactly one of the two
// secret refs.
type PluginConfig struct {
	APIKey     string `yaml:"api_key" doc:"ref of the API key, sent as x-api-key. Exactly one of api_key and oauth_token is required."`
	OAuthToken string `yaml:"oauth_token" doc:"ref of a Claude subscription token (from claude setup-token), sent as a bearer token. Exactly one of api_key and oauth_token is required."`
}

type anthropicPlugin struct{}

// Plugin returns the anthropic plugin.
func Plugin() plugin.Plugin { return anthropicPlugin{} }

func (anthropicPlugin) Name() string { return Name }

// Offline names the proxy.
func (anthropicPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{ProxyNames: []string{Name}, Definitions: definitions()}
}

func checkConfig(dec plugin.Decoder) (PluginConfig, error) {
	var c PluginConfig
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if (c.APIKey == "") == (c.OAuthToken == "") {
		return c, fmt.Errorf("config: plugins.anthropic needs exactly one of api_key and oauth_token")
	}
	return c, nil
}

// Check decodes the config and checks its refs.
func (anthropicPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	c, err := checkConfig(dec)
	if err != nil {
		return err
	}
	for _, k := range []struct{ key, ref string }{{"api_key", c.APIKey}, {"oauth_token", c.OAuthToken}} {
		if k.ref == "" {
			continue
		}
		if err := refs.Check(k.ref); err != nil {
			return fmt.Errorf("config: plugins.anthropic.%s: %w", k.key, err)
		}
	}
	return nil
}

// Build contributes the proxy; the ref resolves at use.
func (anthropicPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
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
	key, ref := "api_key", p.cfg.APIKey
	if p.cfg.OAuthToken != "" {
		key, ref = "oauth_token", p.cfg.OAuthToken
	}
	if p.secrets == nil {
		return fmt.Errorf("proxy %s: %w: no secret resolver", Name, cp.ErrScript)
	}
	v, err := p.secrets.Resolve(ctx, ref)
	if err != nil {
		return fmt.Errorf("proxy %s: %w: %s: %w", Name, cp.ErrScript, key, err)
	}
	for _, h := range []string{"Authorization", "X-Api-Key", "Proxy-Authorization"} {
		req.Header.Del(h)
	}
	if p.cfg.OAuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+v)
	} else {
		req.Header.Set("X-Api-Key", v)
	}
	req.URL.Scheme, req.URL.Host = p.upstream.Scheme, p.upstream.Host
	req.Host = p.upstream.Host
	return nil
}

// dummyKey is the key a sandbox gets: the tools need one, the proxy replaces it.
const dummyKey = "orc-sandbox"

// SandboxProxies is the sandbox side: the host the proxy claims and a dummy
// key; the entrance sends the requests to the proxy.
func (anthropicPlugin) SandboxProxies(plugin.Decoder) ([]plugin.SandboxProxy, error) {
	return []plugin.SandboxProxy{{Name: Name, Hosts: []string{"api.anthropic.com"}, Env: func(string, string) (map[string]string, error) {
		return map[string]string{"ANTHROPIC_API_KEY": dummyKey}, nil
	}}}, nil
}

// CheckAccess accepts only empty settings for the anthropic proxy.
func (anthropicPlugin) CheckAccess(_ plugin.Decoder, name string, settings map[string]any) error {
	if name != Name {
		return fmt.Errorf("anthropic: no proxy %q", name)
	}
	if len(settings) > 0 {
		return fmt.Errorf("anthropic: the proxy takes no settings")
	}
	return nil
}
