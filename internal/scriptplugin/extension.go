package scriptplugin

import (
	"fmt"
	"sort"

	"orc/internal/core"
	"orc/internal/plugin"
)

// extensionExports are the exports of an extension: those of a script plugin
// file that need no config, proxy or schema of their own.
func extensionExports() []string {
	return []string{"nodes", "eventTypes", "poll", "diff", "fetch", "hook"}
}

// extensionLabel names a script in errors and as the path of its module.
func extensionLabel(name, key string) string {
	return "plugins." + name + ".scripts." + key
}

// loadExtension loads the source of plugins.<name>.scripts.<key>.
func loadExtension(name, key, src string) (*scriptPlugin, error) {
	label := extensionLabel(name, key)
	if err := checkBare("script key", key); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	m, err := loadModuleSource(label, src, extensionExports())
	if err != nil {
		return nil, err
	}
	p := &scriptPlugin{
		name: name, cpPath: label, extension: true, source: name + "." + key,
		module: m, config: emptyConfigSchema(),
	}
	if err := p.loadParts(m, label); err != nil {
		return nil, err
	}
	return p, nil
}

// loadExtensions loads the scripts in the order of their keys.
func loadExtensions(name string, scripts map[string]string) ([]string, []*scriptPlugin, error) {
	keys := make([]string, 0, len(scripts))
	for k := range scripts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*scriptPlugin, 0, len(keys))
	for _, k := range keys {
		p, err := loadExtension(name, k, scripts[k])
		if err != nil {
			return nil, nil, err
		}
		out = append(out, p)
	}
	return keys, out, nil
}

// OfflineExtensions returns the node types, event types and definitions of
// the scripts of the plugin called name (key to source), from their static
// exports and with no host: the nodes cannot run. It returns the errors of a
// load, naming plugins.<name>.scripts.<key>.
func OfflineExtensions(name string, scripts map[string]string) (plugin.Contribution, error) {
	keys, ps, err := loadExtensions(name, scripts)
	if err != nil {
		return plugin.Contribution{}, err
	}
	c := plugin.Contribution{NodeTypes: map[string]core.NodeType{}, EventTypes: []string{}}
	owner := map[string]string{}
	claim := func(kind, full, key string) error {
		if prev, ok := owner[kind+" "+full]; ok {
			return fmt.Errorf("%s: the %s type %q is also declared by %s", extensionLabel(name, key), kind, full, extensionLabel(name, prev))
		}
		owner[kind+" "+full] = key
		return nil
	}
	for i, p := range ps {
		for _, n := range p.nodes {
			if err := claim("node", n.full, keys[i]); err != nil {
				return plugin.Contribution{}, err
			}
			c.NodeTypes[n.full] = &scriptNode{p: p, n: n}
		}
		for _, e := range p.events {
			if err := claim("event", e.full, keys[i]); err != nil {
				return plugin.Contribution{}, err
			}
			c.EventTypes = append(c.EventTypes, e.full)
		}
		d := p.definitions()
		c.Definitions.Events = append(c.Definitions.Events, d.Events...)
		c.Definitions.Nodes = append(c.Definitions.Nodes, d.Nodes...)
	}
	return c, nil
}

// BuildExtensions builds the scripts of the plugin called name (key to
// source) over the script clients and the hook secret of built, the plugin's
// own contribution. fetch reaches those clients only; cfg is an empty
// read-only object and there is no secret(). It matches
// plugin.ExtensionBuilder once the scripts are bound.
func BuildExtensions(name string, deps plugin.PluginDeps, built plugin.Contribution, scripts map[string]string) ([]plugin.Extension, error) {
	keys, ps, err := loadExtensions(name, scripts)
	if err != nil {
		return nil, err
	}
	out := make([]plugin.Extension, 0, len(ps))
	for i, p := range ps {
		h := newHost(p, deps, nil, nil)
		h.clients = built.ScriptClients
		h.hookSecret = built.HookSecret
		ext := plugin.Extension{Key: keys[i], NodeTypes: map[string]core.NodeType{}}
		for _, n := range p.nodes {
			ext.NodeTypes[n.full] = &scriptNode{p: p, n: n, host: h}
		}
		for _, e := range p.events {
			ext.EventTypes = append(ext.EventTypes, e.full)
		}
		switch {
		case p.module.Has("poll"):
			if ext.PollInterval, err = h.pollInterval(); err != nil {
				return nil, fmt.Errorf("%s: %w", p.cpPath, err)
			}
			ext.Source, ext.Differ = &scriptSource{host: h}, &scriptDiffer{host: h}
		case p.module.Has("hook"):
			ext.Hook = &scriptHook{host: h}
		}
		out = append(out, ext)
	}
	return out, nil
}
