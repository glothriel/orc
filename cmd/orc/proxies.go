package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"orc/internal/cp"
	"orc/internal/script"
)

// proxyConfig is one proxy of orc.yaml's proxies section: an outside
// service the sandboxes of edges reach through the CP.
type proxyConfig struct {
	// URL is the absolute URL requests go to: its path prefix first, then
	// the request's path.
	URL string `yaml:"url"`
	// Prepare is the body of a JavaScript function that runs on every
	// request (see cp.ScriptParams) and sets the credentials, or refuses.
	Prepare string `yaml:"prepare"`
}

// compiledProxy is a proxy with its url parsed and its script compiled.
type compiledProxy struct {
	base   *url.URL
	script *script.Script
}

// compileProxies checks the url of every proxy and compiles its prepare
// script. It runs at CP start and in orc validate --config.
func compileProxies(proxies map[string]proxyConfig) (map[string]compiledProxy, error) {
	out := make(map[string]compiledProxy, len(proxies))
	for _, name := range sortedKeys(proxies) {
		p := proxies[name]
		section := "proxies." + name
		if name == "" || strings.TrimSpace(name) != name {
			return nil, fmt.Errorf("config: proxies: %q is not a proxy name", name)
		}
		base, err := url.Parse(p.URL)
		if err != nil || base.Scheme == "" || base.Host == "" {
			return nil, fmt.Errorf("config: %s.url: %q is not an absolute URL", section, p.URL)
		}
		if strings.TrimSpace(p.Prepare) == "" {
			return nil, fmt.Errorf("config: %s.prepare: a script is required", section)
		}
		sc, err := script.Compile(section+".prepare", cp.ScriptParams, p.Prepare)
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		out[name] = compiledProxy{base: base, script: sc}
	}
	return out, nil
}

// proxyUpstreams builds the upstreams of the proxies section; plugins
// contribute the functions the scripts call.
func proxyUpstreams(cfg cpConfig, ints *integrations) (map[string]cp.Upstream, error) {
	compiled, err := compileProxies(cfg.Proxies)
	if err != nil {
		return nil, err
	}
	funcs := map[string]cp.ScriptFunc{}
	for _, c := range ints.built {
		for k, f := range c.ScriptFunctions {
			funcs[k] = f
		}
	}
	ups := make(map[string]cp.Upstream, len(compiled))
	for name, p := range compiled {
		ups[name] = &cp.ScriptUpstream{Name: name, Base: p.base, Script: p.script, Funcs: funcs, Secrets: ints.secrets}
	}
	return ups, nil
}

// checkEdgeProxies fails when the edge names a proxy the CP has not: the
// proxies of sandbox.proxies (and the other proxy names the edge uses).
func checkEdgeProxies(cpCfg cpConfig, edgeCfg edgeConfig) error {
	_, pluginProxies, err := edgePlugins(edgeCfg.Plugins, nil)
	if err != nil {
		return err
	}
	names := pluginProxies
	for _, p := range edgeCfg.Sandbox.Proxies {
		names = append(names, p.Name)
	}
	var missing []string
	for _, n := range names {
		if _, ok := cpCfg.Proxies[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("edge %s: proxy %q is not configured on the control plane (proxies: %s)", edgeCfg.ID, missing[0], listOrNone(sortedKeys(cpCfg.Proxies)))
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
