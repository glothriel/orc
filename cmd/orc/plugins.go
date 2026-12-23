package main

import (
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
	"orc/internal/integrations/anthropic"
	"orc/internal/integrations/bwcli"
	"orc/internal/integrations/bwserve"
	"orc/internal/integrations/discord"
	"orc/internal/integrations/feed"
	"orc/internal/integrations/github"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/oci"
	"orc/internal/integrations/op"
	"orc/internal/integrations/opconnect"
	"orc/internal/integrations/openai"
	"orc/internal/integrations/slack"
	"orc/internal/integrations/webhook"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/scriptplugin"
	"orc/internal/secret"
	"orc/internal/sys"
	"orc/internal/worker"
	"orc/internal/worker/handlers"
)

// bundledPlugins is every plugin built into orc: one line each.
func bundledPlugins() []plugin.Plugin {
	return []plugin.Plugin{
		github.Plugin(),
		jira.Plugin(),
		discord.Plugin(),
		slack.Plugin(),
		webhook.Plugin(),
		op.Plugin(),
		opconnect.Plugin(),
		bwserve.Plugin(),
		bwcli.Plugin(),
		oci.Plugin(),
		feed.Plugin(),
		anthropic.Plugin(),
		openai.Plugin(),
	}
}

// newPluginRegistry returns a registry with the bundled plugins and the
// script plugins, which loadScriptPlugins has checked against them.
func newPluginRegistry(script []plugin.Plugin) *plugin.Registry {
	reg := plugin.NewRegistry()
	for _, p := range append(bundledPlugins(), script...) {
		if err := reg.Add(p); err != nil {
			panic(err) // a build defect: the bundled list is fixed, loadScriptPlugins checked the rest
		}
	}
	return reg
}

// loadScriptPlugins loads the script plugins of dir and fails for one whose
// name is a bundled plugin's or reserved by core.
func loadScriptPlugins(dir string) ([]plugin.Plugin, error) {
	scripts, err := scriptplugin.Load(dir)
	if err != nil {
		return nil, err
	}
	reg := plugin.NewRegistry()
	for _, p := range bundledPlugins() {
		if err := reg.Add(p); err != nil {
			panic(err)
		}
	}
	for _, p := range scripts {
		if _, ok := reg.Get(p.Name()); ok {
			return nil, fmt.Errorf("plugins_dir: script plugin %q has the name of a bundled plugin", p.Name())
		}
		if err := reg.Add(p); err != nil {
			return nil, fmt.Errorf("plugins_dir: script plugin: %w", err)
		}
	}
	return scripts, nil
}

// checkPluginNames fails for a name under plugins: that is not a bundled
// plugin, listing the bundled names.
func checkPluginNames(reg *plugin.Registry, cfg map[string]any) error {
	var unknown []string
	for name := range cfg {
		if _, ok := reg.Get(name); !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("config: unknown plugin %q under plugins (plugins: %s)", unknown[0], strings.Join(reg.Names(), ", "))
}

// newSecretChecker returns the static checker of refs: the stores bundled
// plugins offer, and the plugins configured under plugins:.
func newSecretChecker(reg *plugin.Registry, cfg map[string]any) *secret.Checker {
	var known, configured []string
	notBuilt := map[string]string{}
	for _, name := range reg.Names() {
		p, _ := reg.Get(name)
		off := p.Offline(nil)
		if off.HasSecretStore {
			known = append(known, name)
		}
		if off.NotBuilt != "" {
			notBuilt[name] = off.NotBuilt
		}
		if _, ok := cfg[name]; ok {
			configured = append(configured, name)
		}
	}
	return secret.NewChecker(known, configured).WithNotBuilt(notBuilt)
}

// checkPlugins checks the plugin names and the static config of each
// configured plugin, with no environment and no clients.
func checkPlugins(reg *plugin.Registry, cfg map[string]any) error {
	if err := checkPluginNames(reg, cfg); err != nil {
		return err
	}
	refs := newSecretChecker(reg, cfg)
	for _, name := range reg.Names() {
		node, ok := cfg[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		rest, scripts, err := splitScripts(p, name, node)
		if err != nil {
			return err
		}
		if err := p.Check(nodeDecoder(name, rest), refs); err != nil {
			return err
		}
		if len(scripts) > 0 {
			if _, err := scriptplugin.OfflineExtensions(name, scripts); err != nil {
				return fmt.Errorf("config: %w", err)
			}
		}
	}
	return checkUses(reg, cfg)
}

// checkUses fails for a function a configured script plugin declares in uses
// that no configured plugin defines.
func checkUses(reg *plugin.Registry, cfg map[string]any) error {
	offered := map[string]bool{}
	for _, name := range reg.Names() {
		if _, ok := cfg[name]; !ok {
			continue
		}
		p, _ := reg.Get(name)
		for _, f := range p.Offline(nil).Definitions.Functions {
			offered[f.Name] = true
		}
	}
	for _, name := range reg.Names() {
		if _, ok := cfg[name]; !ok {
			continue
		}
		p, _ := reg.Get(name)
		for _, fn := range p.Offline(nil).UsedFunctions {
			if !offered[fn] {
				return fmt.Errorf("config: the script plugin %q uses %q, which no configured plugin defines", name, fn)
			}
		}
	}
	return nil
}

// scriptsKey is the reserved key of a plugin's config: the extensions.
const scriptsKey = "scripts"

// splitScripts takes the reserved key scripts (key to source) off the config
// node of plugin p, before p decodes the rest. A plugin without a script
// client rejects scripts.
func splitScripts(p plugin.Plugin, name string, node any) (any, map[string]string, error) {
	m, ok := node.(map[string]any)
	if !ok {
		return node, nil, nil
	}
	raw, ok := m[scriptsKey]
	if !ok {
		return node, nil, nil
	}
	if !p.Offline(nil).HasScriptClients {
		return nil, nil, fmt.Errorf("config: plugin %q has no script client, so plugins.%s.%s is not allowed", name, name, scriptsKey)
	}
	rawMap, ok := raw.(map[string]any)
	if !ok && raw != nil {
		return nil, nil, fmt.Errorf("config: plugins.%s.%s must be a map from key to script source", name, scriptsKey)
	}
	scripts := map[string]string{}
	for k, v := range rawMap {
		src, ok := v.(string)
		if !ok {
			return nil, nil, fmt.Errorf("config: plugins.%s.%s.%s must be a string with the script source", name, scriptsKey, k)
		}
		scripts[k] = src
	}
	rest := make(map[string]any, len(m))
	for k, v := range m {
		if k != scriptsKey {
			rest[k] = v
		}
	}
	return rest, scripts, nil
}

// nodeDecoder is the strict decoder of a plugin's config node.
func nodeDecoder(name string, node any) yamlDecoder {
	if node == nil {
		node = map[string]any{}
	}
	if m, ok := node.(map[string]any); ok {
		if _, has := m[scriptsKey]; has {
			rest := make(map[string]any, len(m))
			for k, v := range m {
				if k != scriptsKey {
					rest[k] = v
				}
			}
			node = rest // scripts are the extensions', not the plugin's
		}
	}
	return yamlDecoder{label: "plugins." + name, node: node}
}

// yamlDecoder decodes a plugin's config node strictly.
type yamlDecoder struct {
	label string
	node  any
}

func (d yamlDecoder) Decode(v any) error {
	b, err := yaml.Marshal(d.node)
	if err != nil {
		return fmt.Errorf("config: %s: %w", d.label, err)
	}
	if err := yaml.UnmarshalWithOptions(b, v, yaml.DisallowUnknownField()); err != nil {
		return fmt.Errorf("config: %s: %s", d.label, yaml.FormatError(err, false, true))
	}
	return nil
}

// buildPlugins builds the configured plugins in name order and registers
// the secret stores they contribute in deps.Secrets. Nothing is resolved
// here: a store that cannot be reached never stops the start.
func buildPlugins(reg *plugin.Registry, cfg map[string]any, deps plugin.PluginDeps) (map[string]plugin.Contribution, error) {
	if err := checkPluginNames(reg, cfg); err != nil {
		return nil, err
	}
	out := map[string]plugin.Contribution{}
	for _, name := range reg.Names() {
		node, ok := cfg[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		rest, scripts, err := splitScripts(p, name, node)
		if err != nil {
			return nil, err
		}
		var ext plugin.ExtensionBuilder
		if len(scripts) > 0 {
			ext = func(n string, d plugin.PluginDeps, built plugin.Contribution) ([]plugin.Extension, error) {
				return scriptplugin.BuildExtensions(n, d, built, scripts)
			}
		}
		c, err := reg.Build(name, deps, nodeDecoder(name, rest), ext)
		if err != nil {
			return nil, err
		}
		out[name] = c
		if deps.Functions != nil {
			deps.Functions.Register(c)
		}
		if c.SecretStore != nil && deps.Secrets != nil {
			ttl := c.SecretTTL
			if ttl <= 0 {
				ttl = secret.DefaultTTL
			}
			deps.Secrets.Register(name, c.SecretStore, ttl)
		}
	}
	return out, nil
}

// bundledNodes returns the entries of the plugins: of worker.yaml that
// name a bundled plugin. The other names are script plugins, which the worker
// loads from the bundles it gets from the control plane: nothing is decoded
// for them at start.
func bundledNodes(reg *plugin.Registry, cfg map[string]any) map[string]any {
	out := map[string]any{}
	for name, node := range cfg {
		if _, ok := reg.Get(name); ok {
			out[name] = node
		}
	}
	return out
}

// isBundled reports whether name is a bundled plugin.
func isBundled(name string) bool {
	_, ok := newPluginRegistry(nil).Get(name)
	return ok
}

// toolLookup finds a tool among the bundled plugins' (caps) and
// the script plugins' (the set).
func toolLookup(caps map[string]core.Tool, scripts *scriptplugin.WorkerSet) handlers.ToolLookup {
	return func(name string) (core.Tool, error) {
		if c, ok := caps[name]; ok {
			return c, nil
		}
		return scripts.Tool(name)
	}
}

// scriptProxies are the gateways of the script plugins' sandbox proxies.
func scriptProxies(scripts *scriptplugin.WorkerSet) []worker.Proxy {
	var out []worker.Proxy
	for _, px := range scripts.SandboxProxies() {
		out = append(out, worker.Proxy{Name: px.Name, Env: px.Env, Port: px.Port, NoToken: px.NoToken, Hosts: px.Hosts, Daemon: px.Daemon})
	}
	return out
}

// workerPluginSetup is the worker's form of a plugin's plugin setup: dec is
// the plugin's worker.yaml node (nil if none), proxies its full proxy names.
func workerPluginSetup(name string, pp plugin.PluginSetupPlugin, dec plugin.Decoder, proxies []string) worker.PluginSetup {
	return worker.PluginSetup{Plugin: name, Proxies: slices.Clone(proxies),
		Run: func(granted map[string]map[string]any) ([]string, error) {
			ps, err := pp.PluginSetup(dec, granted)
			return ps.Commands, err
		}}
}

// scriptPluginSetups are the plugin setups of the script plugins.
func scriptPluginSetups(scripts *scriptplugin.WorkerSet) []worker.PluginSetup {
	var out []worker.PluginSetup
	for _, ps := range scripts.PluginSetups() {
		out = append(out, worker.PluginSetup{Plugin: ps.Plugin, Proxies: ps.Proxies, Run: ps.Run})
	}
	return out
}

// workerPlugins checks the plugins: of worker.yaml and returns the tools
// an agent node can grant, by name, and the proxy names they read. Only
// configured plugins contribute. tunnel is nil when only checking.
func workerPlugins(cfg map[string]any, tunnel core.EgressTunnel) (map[string]core.Tool, []string, error) {
	reg := newPluginRegistry(nil)
	cfg = bundledNodes(reg, cfg)
	caps := map[string]core.Tool{}
	var proxies []string
	for _, name := range reg.Names() {
		node, ok := cfg[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		ep, ok := p.(plugin.WorkerPlugin)
		if !ok {
			if _, sandboxOnly := p.(plugin.SandboxPlugin); sandboxOnly {
				continue
			}
			return nil, nil, fmt.Errorf("config: plugin %q has nothing to configure on the worker (plugins.%s)", name, name)
		}
		c, err := ep.Tools(tunnel, nodeDecoder(name, node))
		if err != nil {
			return nil, nil, err
		}
		for _, capab := range c.Tools {
			caps[capab.Name()] = capab
		}
		proxies = append(proxies, c.Proxies...)
	}
	return caps, proxies, nil
}

// pluginUI returns the UI entries of contributions, sorted by plugin name.
func pluginUI(cs map[string]plugin.Contribution) []core.UIEntry {
	var out []core.UIEntry
	for _, name := range sortedKeys(cs) {
		out = append(out, cs[name].UI...)
	}
	return out
}

// pluginNodeTypes returns the node types of contributions, keyed by name.
func pluginNodeTypes(cs map[string]plugin.Contribution) map[string]core.NodeType {
	out := map[string]core.NodeType{}
	for _, c := range cs {
		for t, nt := range c.NodeTypes {
			out[t] = nt
		}
	}
	return out
}

// offlineExtensions returns what the scripts of plugin n in cfg declare; a
// config that checkPlugins has accepted has no error here.
func offlineExtensions(reg *plugin.Registry, cfg map[string]any, n string) plugin.Contribution {
	p, ok := reg.Get(n)
	if !ok {
		return plugin.Contribution{}
	}
	_, scripts, err := splitScripts(p, n, cfg[n])
	if err != nil || len(scripts) == 0 {
		return plugin.Contribution{}
	}
	c, err := scriptplugin.OfflineExtensions(n, scripts)
	if err != nil {
		return plugin.Contribution{}
	}
	return c
}

// offlineNodeTypes returns the node types of the named plugins from
// Offline() and of their configured extensions in cfg, or of every bundled
// plugin when names is nil.
func offlineNodeTypes(reg *plugin.Registry, cfg map[string]any, names []string) map[string]core.NodeType {
	if names == nil {
		names = reg.Names()
	}
	out := map[string]core.NodeType{}
	for _, n := range names {
		if p, ok := reg.Get(n); ok {
			for t, nt := range p.Offline(nil).NodeTypes {
				out[t] = nt
			}
		}
		for t, nt := range offlineExtensions(reg, cfg, n).NodeTypes {
			out[t] = nt
		}
	}
	return out
}

// offlineEventTypes returns the event types the named plugins (every
// bundled plugin when names is nil) and their configured extensions in cfg
// declare.
func offlineEventTypes(reg *plugin.Registry, cfg map[string]any, names []string) []string {
	if names == nil {
		names = reg.Names()
	}
	var out []string
	for _, n := range names {
		if p, ok := reg.Get(n); ok {
			out = append(out, p.Offline(nil).EventTypes...)
		}
		out = append(out, offlineExtensions(reg, cfg, n).EventTypes...)
	}
	return out
}

// builtEventTypes returns the event types the built contributions declare.
func builtEventTypes(built map[string]plugin.Contribution) []string {
	var out []string
	for _, n := range sortedKeys(built) {
		out = append(out, built[n].EventTypes...)
	}
	return out
}

// unknownTypeHint explains an unknown node type "<plugin>.<name>" whose
// plugin is bundled but not configured, and the removed type repos.catalog.
func unknownTypeHint(reg *plugin.Registry, configured map[string]any) func(string) string {
	return func(nodeType string) string {
		if nodeType == "repos.catalog" {
			return "the node type repos.catalog was removed (see docs/migrations/v0.20.0.md)"
		}
		name, _, ok := strings.Cut(nodeType, ".")
		if !ok {
			return ""
		}
		if _, bundled := reg.Get(name); !bundled {
			return ""
		}
		if _, on := configured[name]; on {
			return ""
		}
		return fmt.Sprintf("plugin %q is not configured (add plugins.%s to orc.yaml)", name, name)
	}
}

// gitHostFiles returns the repository file reader of the only configured
// plugin that has a git host, built from its file reader hook alone
// (validate compares central manifests with repository files).
func gitHostFiles(cfg cpConfig) (nodes.RepoFiles, error) {
	reg := newPluginRegistry(cfg.script)
	var hosts []string
	for name := range cfg.Plugins {
		if p, ok := reg.Get(name); ok && p.Offline(nil).HasGitHost {
			hosts = append(hosts, name)
		}
	}
	if len(hosts) != 1 {
		return nil, fmt.Errorf("config: no single plugin with a git host to read repository files from")
	}
	p, _ := reg.Get(hosts[0])
	gp, ok := p.(plugin.GitHostPlugin)
	if !ok {
		return nil, fmt.Errorf("config: plugin %q has no file reader", hosts[0])
	}
	return gp.GitFiles(plugin.PluginDeps{Clock: sys.NewClock(), Logger: slog.Default()}, nodeDecoder(hosts[0], cfg.Plugins[hosts[0]]))
}

// sandboxPlugins is the sandbox side the plugins contribute to a worker.
type sandboxPlugins struct {
	// proxies are the sandbox proxies of every plugin, in plugin name order.
	proxies []plugin.SandboxProxy
	// byPlugin maps a plugin to its proxy names.
	byPlugin map[string][]string
	// configured are the proxy names of plugins that have a node in
	// worker.yaml and depend on it; the config-free ones are not listed.
	configured []string
	// gitProxy is the proxy name of the one bundled git host plugin.
	gitProxy string
	// setups are the plugin setups of the plugins that have the hook.
	setups []worker.PluginSetup
}

// workerSandboxPlugins collects the sandbox proxies of every bundled plugin
// (a plugin without a node in cfg gets a nil Decoder and returns its
// config-free proxies) and the git proxy name of the git host plugin. Not
// exactly one git host plugin, or a git proxy it does not serve, is an
// error.
func workerSandboxPlugins(cfg map[string]any) (sandboxPlugins, error) {
	reg := newPluginRegistry(nil)
	cfg = bundledNodes(reg, cfg)
	out := sandboxPlugins{byPlugin: map[string][]string{}}
	var gitHosts []string
	for _, name := range reg.Names() {
		p, _ := reg.Get(name)
		node, configured := cfg[name]
		var proxies []plugin.SandboxProxy
		if sp, ok := p.(plugin.SandboxPlugin); ok {
			var dec plugin.Decoder
			if configured {
				dec = nodeDecoder(name, node)
			}
			var err error
			if proxies, err = sp.SandboxProxies(dec); err != nil {
				return sandboxPlugins{}, fmt.Errorf("plugin %q: %w", name, err)
			}
		}
		for _, px := range proxies {
			out.proxies = append(out.proxies, px)
			out.byPlugin[name] = append(out.byPlugin[name], px.Name)
		}
		if sp, ok := p.(plugin.SandboxPlugin); ok && configured {
			free, err := sp.SandboxProxies(nil)
			if err != nil {
				return sandboxPlugins{}, fmt.Errorf("plugin %q: %w", name, err)
			}
			for _, px := range proxies {
				if !slices.ContainsFunc(free, func(f plugin.SandboxProxy) bool { return f.Name == px.Name }) {
					out.configured = append(out.configured, px.Name)
				}
			}
		}
		if pp, ok := p.(plugin.PluginSetupPlugin); ok && len(proxies) > 0 {
			var dec plugin.Decoder
			if configured {
				dec = nodeDecoder(name, node)
			}
			out.setups = append(out.setups, workerPluginSetup(name, pp, dec, out.byPlugin[name]))
		}
		if gh, ok := p.(plugin.GitHostPlugin); ok {
			gitHosts = append(gitHosts, name)
			out.gitProxy = gh.GitProxy()
			if !slices.Contains(out.byPlugin[name], out.gitProxy) {
				return sandboxPlugins{}, fmt.Errorf("plugin %q: git proxy %q is not among its sandbox proxies", name, out.gitProxy)
			}
		}
	}
	if len(gitHosts) != 1 {
		return sandboxPlugins{}, fmt.Errorf("the build must bundle exactly one git host plugin, it has %d (%s)", len(gitHosts), listOrNone(gitHosts))
	}
	return out, nil
}

// declaredToolProxies are the proxies the control plane's plugins declare for
// their tools, by tool name.
func declaredToolProxies(built map[string]plugin.Contribution) map[string][]string {
	out := map[string][]string{}
	for _, c := range built {
		for _, t := range c.Definitions.Tools {
			out[t.Name] = t.Proxies
		}
	}
	return out
}

// bundledToolProxies are the proxies the bundled tools of a worker may call,
// by tool name.
func bundledToolProxies(tools map[string]core.Tool) map[string][]string {
	out := make(map[string][]string, len(tools))
	for name, t := range tools {
		out[name] = t.Proxies()
	}
	return out
}
