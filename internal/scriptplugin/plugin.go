package scriptplugin

import (
	"fmt"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/script"
	"orc/internal/secret"
)

type eventType struct {
	full    string
	summary string
	data    *schema
}

type nodeType struct {
	full    string
	params  *schema
	ports   []string
	summary string
}

type tool struct {
	full    string
	params  *schema
	proxies []string
}

// scriptPlugin is one script plugin: the static parts of its files, read at
// load.
type scriptPlugin struct {
	name       string
	cpPath     string
	workerPath string

	// extension is set for an extension script: name is the plugin it
	// extends, cpPath reads plugins.<name>.scripts.<key> and source is
	// "<name>.<key>", the name of its source and hook.
	extension bool
	source    string

	// the control plane file
	module *script.Module
	config *schema
	// uses are the script functions of other plugins the file declares.
	uses    []string
	events  []eventType
	proxies []string
	// proxyKeys maps the full name of a proxy to its key in the export.
	proxyKeys map[string]string
	nodes     []nodeType
	// pollInterval is poll.interval when it is a string; 0 for a function.
	pollInterval time.Duration

	// the worker file
	workerSource   string
	workerModule   *script.Module
	workerConfig   *schema
	tools          []tool
	sandboxProxies []string
	// sandboxKeys is parallel to sandboxProxies: the export key of each.
	sandboxKeys []sandboxKey
	// sandboxHosts is parallel to sandboxProxies: the hosts each claims.
	sandboxHosts [][]string
	// hasPluginSetup is whether the worker file exports pluginSetup.
	hasPluginSetup bool
}

type sandboxKey struct {
	key    string
	hasEnv bool
}

var _ plugin.Plugin = (*scriptPlugin)(nil)

func (p *scriptPlugin) Name() string { return p.name }

// sourceName is the name of the plugin's source and hook: the plugin's name,
// or "<name>.<key>" for an extension.
func (p *scriptPlugin) sourceName() string {
	if p.source != "" {
		return p.source
	}
	return p.name
}

// what describes the plugin in definitions.
func (p *scriptPlugin) what() string {
	if p.extension {
		return "extension " + p.sourceName()
	}
	return p.name + " script plugin"
}

// decode decodes plugins.<name> of orc.yaml against the configSchema.
func (p *scriptPlugin) decode(cfg plugin.Decoder, refs *secret.Checker) (map[string]any, error) {
	out, _, err := p.decodeRefs(cfg, refs)
	return out, err
}

// decodeRefs is decode that also returns the refs of the config.
func (p *scriptPlugin) decodeRefs(cfg plugin.Decoder, refs *secret.Checker) (map[string]any, []string, error) {
	if p.module == nil {
		return nil, nil, fmt.Errorf("config: plugins.%s: the plugin has no control plane file %s", p.name, p.name+cpSuffix)
	}
	var raw map[string]any
	if err := cfg.Decode(&raw); err != nil {
		return nil, nil, err
	}
	out, found, err := p.config.decode(raw, refs)
	if err != nil {
		return nil, nil, fmt.Errorf("config: plugins.%s: %w", p.name, err)
	}
	return out, found, nil
}

// Check decodes the config against the configSchema and checks its refs.
func (p *scriptPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	_, err := p.decode(cfg, refs)
	return err
}

// Build checks the config and adds the parts that run the script: the
// proxies and the hook.
func (p *scriptPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	conf, refs, err := p.decodeRefs(cfg, nil)
	if err != nil {
		return plugin.Contribution{}, err
	}
	c := p.Offline(cfg)
	h := newHost(p, deps, conf, refs)
	if len(p.proxies) > 0 {
		c.Proxies = map[string]cp.Proxy{}
		for _, full := range p.proxies {
			px, err := h.newProxy(full)
			if err != nil {
				return plugin.Contribution{}, err
			}
			c.Proxies[full] = px
		}
		h.clients = c.Proxies
	}
	c.NodeTypes = map[string]core.NodeType{}
	for _, n := range p.nodes {
		c.NodeTypes[n.full] = &scriptNode{p: p, n: n, host: h}
	}
	switch {
	case p.module.Has("poll"):
		src := &scriptSource{host: h}
		if c.PollInterval, err = h.pollInterval(); err != nil {
			return plugin.Contribution{}, err
		}
		c.Source, c.Differ = src, &scriptDiffer{host: h}
	case p.module.Has("hook"):
		c.Hook = &scriptHook{host: h}
	}
	return c, nil
}

// Offline lists the prefixed event types and proxy names and the
// definitions, from the static exports only.
func (p *scriptPlugin) Offline(plugin.Decoder) plugin.Contribution {
	c := plugin.Contribution{
		EventTypes: []string{},
		UI:         []core.UIEntry{p.uiEntry()},
	}
	for _, e := range p.events {
		c.EventTypes = append(c.EventTypes, e.full)
	}
	c.UsedFunctions = append([]string{}, p.uses...)
	c.ProxyNames = append([]string{}, p.proxies...)
	c.Definitions = p.definitions()
	if len(p.nodes) > 0 {
		c.NodeTypes = map[string]core.NodeType{}
		for _, n := range p.nodes {
			c.NodeTypes[n.full] = &scriptNode{p: p, n: n}
		}
	}
	return c
}

// uiEntry is the generic entry of a script plugin: its name as the label.
func (p *scriptPlugin) uiEntry() core.UIEntry {
	return core.UIEntry{System: p.name, Kind: "subject", Label: p.name, Icon: []string{
		"M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1Zm0 1.5a5.5 5.5 0 1 1 0 11 5.5 5.5 0 0 1 0-11Z",
	}}
}

func (p *scriptPlugin) definitions() core.Definitions {
	var d core.Definitions
	for _, e := range p.events {
		def := core.EventDef{Type: e.full, Summary: e.summary}
		if def.Summary == "" {
			def.Summary = "An event of the " + p.what() + "."
		}
		if e.data != nil {
			def.Data = e.data.fields()
		}
		d.Events = append(d.Events, def)
	}
	for _, n := range p.proxies {
		d.Proxies = append(d.Proxies, core.ProxyDef{Name: n, Summary: "A proxy of the " + p.name + " script plugin."})
	}
	for _, n := range p.nodes {
		d.Nodes = append(d.Nodes, n.def(p.what()))
	}
	if p.module != nil && !p.extension {
		d.Configs = append(d.Configs, core.ConfigDef{File: "orc.yaml", Path: "plugins." + p.name,
			Summary: "The config of the " + p.name + " script plugin on the control plane.", Keys: p.config.keys()})
	}
	if p.workerModule != nil {
		d.Configs = append(d.Configs, core.ConfigDef{File: "worker.yaml", Path: "plugins." + p.name,
			Summary: "The config of the " + p.name + " script plugin on a worker.", Keys: p.workerConfig.keys()})
	}
	return d
}
