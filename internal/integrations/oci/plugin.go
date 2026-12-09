// Package oci is the oci plugin: registry bearer tokens for proxy prepare
// scripts (oci.token) and one read-only proxy per configured registry.
package oci

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"sort"

	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "oci"

// namePattern is what a registry name may be: it becomes part of the proxy
// name, oci-<name>.
var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Registry is one entry of plugins.oci.registries on the control plane.
type Registry struct {
	URL      string `yaml:"url"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// PluginConfig is the plugins.oci section. On the control plane (orc.yaml)
// Registries is a map of name to Registry; in edge.yaml it is a list of
// registry names.
type PluginConfig struct {
	Registries any `yaml:"registries"`
}

type ociPlugin struct{}

// Plugin returns the oci plugin.
func Plugin() plugin.Plugin { return ociPlugin{} }

func (ociPlugin) Name() string { return Name }

// ProxyName is the name of the proxy of a registry.
func ProxyName(registry string) string { return Name + "-" + registry }

// GatewayPort is the stable port of the gateway of a registry in a sandbox.
func GatewayPort(registry string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(registry))
	return 30000 + int(h.Sum32()%10000)
}

// registryNames returns the sorted registry names of a config, from either
// the map of the control plane or the list of the edge.
func registryNames(c PluginConfig) ([]string, error) {
	var names []string
	switch v := c.Registries.(type) {
	case nil:
	case map[string]any:
		for n := range v {
			names = append(names, n)
		}
	case map[any]any:
		for k := range v {
			s, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("config: plugins.oci.registries: name %v is not a string", k)
			}
			names = append(names, s)
		}
	case []any:
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("config: plugins.oci.registries: %v is not a registry name", e)
			}
			names = append(names, s)
		}
	default:
		return nil, fmt.Errorf("config: plugins.oci.registries: must be a map or a list")
	}
	sort.Strings(names)
	for _, n := range names {
		if !namePattern.MatchString(n) {
			return nil, fmt.Errorf("config: plugins.oci.registries: %q: a name is lowercase letters, digits and '-'", n)
		}
	}
	return names, nil
}

func decode(cfg plugin.Decoder) (PluginConfig, error) {
	var c PluginConfig
	if cfg == nil {
		return c, nil
	}
	err := cfg.Decode(&c)
	return c, err
}

// registries decodes the control plane's registries, each with its url and
// credentials.
func registries(cfg plugin.Decoder) (map[string]Registry, error) {
	var raw struct {
		Registries map[string]Registry `yaml:"registries"`
	}
	if cfg != nil {
		if err := cfg.Decode(&raw); err != nil {
			return nil, err
		}
	}
	return raw.Registries, nil
}

// Offline lists the proxy names of the configured registries.
func (ociPlugin) Offline(cfg plugin.Decoder) plugin.Contribution {
	c, err := decode(cfg)
	if err != nil {
		return plugin.Contribution{}
	}
	names, err := registryNames(c)
	if err != nil {
		return plugin.Contribution{}
	}
	var out []string
	for _, n := range names {
		out = append(out, ProxyName(n))
	}
	return plugin.Contribution{ProxyNames: out}
}

// Check decodes the config strictly and checks the registries and refs.
func (ociPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	c, err := decode(cfg)
	if err != nil {
		return err
	}
	if _, err := registryNames(c); err != nil {
		return err
	}
	if _, isList := c.Registries.([]any); isList {
		return nil
	}
	regs, err := registries(cfg)
	if err != nil {
		return err
	}
	for _, n := range sortedNames(regs) {
		r := regs[n]
		if err := checkURL(r.URL); err != nil {
			return fmt.Errorf("config: plugins.oci.registries.%s.url: %w", n, err)
		}
		for key, ref := range map[string]string{"username": r.Username, "password": r.Password} {
			if ref == "" {
				return fmt.Errorf("config: plugins.oci.registries.%s.%s is required", n, key)
			}
			if err := refs.Check(ref); err != nil {
				return fmt.Errorf("config: plugins.oci.registries.%s.%s: %w", n, key, err)
			}
		}
	}
	return nil
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Build contributes oci.token and one proxy per registry.
func (ociPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	c, err := decode(cfg)
	if err != nil {
		return plugin.Contribution{}, err
	}
	if _, err := registryNames(c); err != nil {
		return plugin.Contribution{}, err
	}
	tk := newTokens(deps.Clock, nil)
	out := plugin.Contribution{
		ScriptFunctions: map[string]cp.ScriptFunc{"oci.token": cp.ScriptFunc(tk.Func())},
	}
	regs, err := registries(cfg)
	if err != nil {
		return plugin.Contribution{}, err
	}
	for _, n := range sortedNames(regs) {
		r := regs[n]
		px, err := newProxy(n, r, deps.Secrets, tk)
		if err != nil {
			return plugin.Contribution{}, err
		}
		if out.Proxies == nil {
			out.Proxies = map[string]cp.Proxy{}
		}
		out.Proxies[ProxyName(n)] = px
	}
	return out, nil
}

// SandboxProxies gives the gateway of each registry listed in edge.yaml: no
// variables, no token check (a container runtime sends none) and a port
// derived from the name. Two registries with the same port are an error.
func (ociPlugin) SandboxProxies(cfg plugin.Decoder) ([]plugin.SandboxProxy, error) {
	c, err := decode(cfg)
	if err != nil {
		return nil, err
	}
	names, err := registryNames(c)
	if err != nil {
		return nil, err
	}
	byPort := map[int]string{}
	var out []plugin.SandboxProxy
	for _, n := range names {
		p := GatewayPort(n)
		if other, ok := byPort[p]; ok {
			return nil, fmt.Errorf("config: plugins.oci.registries: %q and %q both get port %d; rename one", other, n, p)
		}
		byPort[p] = n
		out = append(out, plugin.SandboxProxy{
			Name:    ProxyName(n),
			Env:     func(string, string) (map[string]string, error) { return map[string]string{}, nil },
			Port:    p,
			NoToken: true,
		})
	}
	return out, nil
}

// CheckEgress accepts an oci-<name> proxy with no settings.
func (ociPlugin) CheckEgress(cfg plugin.Decoder, proxy string, settings map[string]any) error {
	c, err := decode(cfg)
	if err != nil {
		return err
	}
	names, err := registryNames(c)
	if err != nil {
		return err
	}
	for _, n := range names {
		if ProxyName(n) == proxy {
			if len(settings) > 0 {
				return fmt.Errorf("oci: proxy %q takes no settings", proxy)
			}
			return nil
		}
	}
	return fmt.Errorf("oci: no proxy %q", proxy)
}
