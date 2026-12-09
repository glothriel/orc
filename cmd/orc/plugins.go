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
	"orc/internal/integrations/github"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/oci"
	"orc/internal/integrations/op"
	"orc/internal/integrations/opconnect"
	"orc/internal/integrations/openai"
	"orc/internal/integrations/slack"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
	"orc/internal/sys"
)

// bundledPlugins is every plugin built into orc: one line each.
func bundledPlugins() []plugin.Plugin {
	return []plugin.Plugin{
		github.Plugin(),
		jira.Plugin(),
		slack.Plugin(),
		op.Plugin(),
		opconnect.Plugin(),
		bwserve.Plugin(),
		bwcli.Plugin(),
		oci.Plugin(),
		anthropic.Plugin(),
		openai.Plugin(),
	}
}

// newPluginRegistry returns a registry with the bundled plugins.
func newPluginRegistry() *plugin.Registry {
	reg := plugin.NewRegistry()
	for _, p := range bundledPlugins() {
		if err := reg.Add(p); err != nil {
			panic(err) // a build defect: the bundled list is fixed
		}
	}
	return reg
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
	return fmt.Errorf("config: unknown plugin %q under plugins (bundled plugins: %s)", unknown[0], strings.Join(reg.Names(), ", "))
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
		if err := p.Check(nodeDecoder(name, node), refs); err != nil {
			return err
		}
	}
	return nil
}

// nodeDecoder is the strict decoder of a plugin's config node.
func nodeDecoder(name string, node any) yamlDecoder {
	if node == nil {
		node = map[string]any{}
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
		c, err := reg.Build(name, deps, nodeDecoder(name, node))
		if err != nil {
			return nil, err
		}
		out[name] = c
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

// edgePlugins checks the plugins: of edge.yaml and returns the capabilities
// an agent node can grant, by name, and the proxy names they read. Only
// configured plugins contribute. tunnel is nil when only checking.
func edgePlugins(cfg map[string]any, tunnel core.EgressTunnel) (map[string]core.Capability, []string, error) {
	reg := newPluginRegistry()
	if err := checkPluginNames(reg, cfg); err != nil {
		return nil, nil, err
	}
	caps := map[string]core.Capability{}
	var proxies []string
	for _, name := range reg.Names() {
		node, ok := cfg[name]
		if !ok {
			continue
		}
		p, _ := reg.Get(name)
		ep, ok := p.(plugin.EdgePlugin)
		if !ok {
			if _, sandboxOnly := p.(plugin.SandboxPlugin); sandboxOnly {
				continue
			}
			return nil, nil, fmt.Errorf("config: plugin %q has nothing to configure on the edge (plugins.%s)", name, name)
		}
		c, err := ep.Capabilities(tunnel, nodeDecoder(name, node))
		if err != nil {
			return nil, nil, err
		}
		for _, capab := range c.Capabilities {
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

// offlineNodeTypes returns the node types of the named plugins from
// Offline(), or of every bundled plugin when names is nil.
func offlineNodeTypes(reg *plugin.Registry, names []string) map[string]core.NodeType {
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
	}
	return out
}

// offlineEventTypes returns the event types the named plugins (every
// bundled plugin when names is nil) declare.
func offlineEventTypes(reg *plugin.Registry, names []string) []string {
	if names == nil {
		names = reg.Names()
	}
	var out []string
	for _, n := range names {
		if p, ok := reg.Get(n); ok {
			out = append(out, p.Offline(nil).EventTypes...)
		}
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

// offlineCatalog reports whether the named plugins (every bundled plugin
// when names is nil) contribute both a git host and a project catalog,
// which registers repos.catalog.
func offlineCatalog(reg *plugin.Registry, names []string) bool {
	if names == nil {
		names = reg.Names()
	}
	host, projects := false, false
	for _, n := range names {
		if p, ok := reg.Get(n); ok {
			c := p.Offline(nil)
			host = host || c.HasGitHost
			projects = projects || c.HasProjects
		}
	}
	return host && projects
}

// projectCatalog merges the project catalogs of contributions, nil without
// one.
func projectCatalog(cs map[string]plugin.Contribution) *plugin.ProjectCatalog {
	var catalogs []*plugin.ProjectCatalog
	for _, name := range sortedKeys(cs) {
		if p := cs[name].Projects; p != nil {
			catalogs = append(catalogs, p)
		}
	}
	if len(catalogs) == 0 {
		return nil
	}
	return &plugin.ProjectCatalog{
		Repos: func(project string) ([]string, bool) {
			for _, c := range catalogs {
				if repos, ok := c.Repos(project); ok {
					return repos, true
				}
			}
			return nil, false
		},
		Project: func(subject string) (string, bool) {
			for _, c := range catalogs {
				if project, ok := c.Project(subject); ok {
					return project, true
				}
			}
			return "", false
		},
	}
}

// unknownTypeHint explains an unknown node type "<plugin>.<name>" whose
// plugin is bundled but not configured.
func unknownTypeHint(reg *plugin.Registry, configured map[string]any) func(string) string {
	return func(nodeType string) string {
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
	reg := newPluginRegistry()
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

// sandboxPlugins is the sandbox side the plugins contribute to an edge.
type sandboxPlugins struct {
	// proxies are the sandbox proxies of every plugin, in plugin name order.
	proxies []plugin.SandboxProxy
	// byPlugin maps a plugin to its proxy names.
	byPlugin map[string][]string
	// configured are the proxy names of plugins that have a node in
	// edge.yaml and depend on it; the config-free ones are not listed.
	configured []string
	// gitProxy is the proxy name of the one bundled git host plugin.
	gitProxy string
}

// edgeSandboxPlugins collects the sandbox proxies of every bundled plugin
// (a plugin without a node in cfg gets a nil Decoder and returns its
// config-free proxies) and the git proxy name of the git host plugin. Not
// exactly one git host plugin, or a git proxy it does not serve, is an
// error.
func edgeSandboxPlugins(cfg map[string]any) (sandboxPlugins, error) {
	reg := newPluginRegistry()
	if err := checkPluginNames(reg, cfg); err != nil {
		return sandboxPlugins{}, err
	}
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
