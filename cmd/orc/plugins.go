package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
	"orc/internal/integrations/slack"
	"orc/internal/plugin"
)

// bundledPlugins is every plugin built into orc: one line each.
func bundledPlugins() []plugin.Plugin {
	return []plugin.Plugin{
		slack.Plugin(),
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

// yamlDecoder decodes a plugin's config node strictly.
type yamlDecoder struct {
	name string
	node any
}

func (d yamlDecoder) Decode(v any) error {
	b, err := yaml.Marshal(d.node)
	if err != nil {
		return fmt.Errorf("config: plugins.%s: %w", d.name, err)
	}
	if err := yaml.UnmarshalWithOptions(b, v, yaml.DisallowUnknownField()); err != nil {
		return fmt.Errorf("config: plugins.%s: %s", d.name, yaml.FormatError(err, false, true))
	}
	return nil
}

// buildPlugins builds the configured plugins in name order.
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
		if node == nil {
			node = map[string]any{}
		}
		c, err := reg.Build(name, deps, yamlDecoder{name: name, node: node})
		if err != nil {
			return nil, err
		}
		out[name] = c
	}
	return out, nil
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
			for t, nt := range p.Offline().NodeTypes {
				out[t] = nt
			}
		}
	}
	return out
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
