package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/script"
)

// proxyConfig is one proxy of orc.yaml's proxies section: an outside
// system the sandboxes of edges reach through the CP.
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

// proxyEntries builds the proxies of the proxies section; plugins
// contribute the functions the scripts call.
func proxyEntries(cfg cpConfig, ints *integrations) (map[string]cp.Proxy, error) {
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
	ups := make(map[string]cp.Proxy, len(compiled))
	for _, name := range sortedKeys(ints.built) {
		for _, pn := range sortedKeys(ints.built[name].Proxies) {
			if _, ok := compiled[pn]; ok {
				return nil, fmt.Errorf("config: proxies.%s is also provided by plugin %q", pn, name)
			}
			ups[pn] = ints.built[name].Proxies[pn]
		}
	}
	for name, p := range compiled {
		ups[name] = &cp.ScriptProxy{Name: name, Base: p.base, Script: p.script, Funcs: funcs, Secrets: ints.secrets}
	}
	return ups, nil
}

// pluginProxyNames returns the proxy names the configured plugins provide,
// each with the name of its plugin.
func pluginProxyNames(cfg map[string]any) map[string]string {
	reg := newPluginRegistry()
	out := map[string]string{}
	for _, name := range reg.Names() {
		node, ok := cfg[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		for _, n := range p.Offline(nodeDecoder(name, node)).ProxyNames {
			out[n] = name
		}
	}
	return out
}

// checkProxyClashes fails when a proxy of the proxies section is also
// provided by a configured plugin.
func checkProxyClashes(cfg cpConfig) error {
	provided := pluginProxyNames(cfg.Plugins)
	for _, n := range sortedKeys(cfg.Proxies) {
		if pl, ok := provided[n]; ok {
			return fmt.Errorf("config: proxies.%s is also provided by plugin %q", n, pl)
		}
	}
	return nil
}

// edgeCPProxies are the proxy names the edge needs the CP to have: the
// hand-written ones, the ones its capabilities read and the sandbox proxies
// of plugins configured in edge.yaml (the config-free ones are not listed).
func edgeCPProxies(edgeCfg edgeConfig) ([]string, error) {
	_, names, err := edgePlugins(edgeCfg.Plugins, nil)
	if err != nil {
		return nil, err
	}
	pl, err := edgeSandboxPlugins(edgeCfg.Plugins)
	if err != nil {
		return nil, err
	}
	names = append(names, pl.configured...)
	for _, p := range edgeCfg.Sandbox.Proxies {
		names = append(names, p.Name)
	}
	return names, nil
}

// checkEdgeProxies fails when the edge names a proxy the CP has not: the
// proxies of sandbox.proxies (and the other proxy names the edge uses).
func checkEdgeProxies(cpCfg cpConfig, edgeCfg edgeConfig) error {
	names, err := edgeCPProxies(edgeCfg)
	if err != nil {
		return err
	}
	provided := pluginProxyNames(cpCfg.Plugins)
	have := sortedKeys(cpCfg.Proxies)
	have = append(have, sortedKeys(provided)...)
	sort.Strings(have)
	var missing []string
	for _, n := range names {
		_, inCfg := cpCfg.Proxies[n]
		_, inPlugin := provided[n]
		if !inCfg && !inPlugin {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return fmt.Errorf("edge %s: proxy %q is not configured on the control plane (proxies: %s)", edgeCfg.ID, missing[0], listOrNone(have))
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

// egressChecker returns the dispatcher's check of one rendered egress entry:
// the settings go to the plugin that provides the proxy; a hand-written proxy
// has none.
func egressChecker(cfg cpConfig) func(proxy string, settings map[string]any) error {
	reg := newPluginRegistry()
	provided := pluginProxyNames(cfg.Plugins)
	return func(proxy string, settings map[string]any) error {
		name, ok := provided[proxy]
		if !ok {
			return nil
		}
		p, _ := reg.Get(name)
		ep, ok := p.(plugin.EgressPlugin)
		if !ok {
			return nil
		}
		return ep.CheckEgress(nodeDecoder(name, cfg.Plugins[name]), proxy, settings)
	}
}
