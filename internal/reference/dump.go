// Package reference builds the dump of everything the core and the plugins
// define, and renders the reference part of docs/ from it.
package reference

import (
	"fmt"
	"sort"

	"orc/internal/core"
	"orc/internal/plugin"
)

// Version is the version of the dump's format.
const Version = 1

// CoreName is the entry of the core.
const CoreName = "core"

// Dump is the versioned document `orc docs dump` prints and the renderer reads.
type Dump struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Node is a node type with its resolved prose.
type Node struct {
	core.NodeDef
	Prose string `json:"prose,omitempty"`
}

// Event is an event type with its resolved prose.
type Event struct {
	core.EventDef
	Prose string `json:"prose,omitempty"`
}

// Capability is a worker capability with its resolved prose.
type Capability struct {
	core.CapabilityDef
	Prose string `json:"prose,omitempty"`
}

// Config is a config section with its reflected keys and resolved prose.
type Config struct {
	core.ConfigDef
	Keys  []core.ConfigKey `json:"keys,omitempty"`
	Prose string           `json:"prose,omitempty"`
}

// Proxy is a proxy with its resolved prose.
type Proxy struct {
	core.ProxyDef
	Prose string `json:"prose,omitempty"`
}

// Function is a script function with its resolved prose.
type Function struct {
	core.FunctionDef
	Prose string `json:"prose,omitempty"`
}

// Store is a secret store with its resolved prose.
type Store struct {
	core.StoreDef
	Prose string `json:"prose,omitempty"`
}

// Entry is everything the core or one plugin defines.
type Entry struct {
	Name         string       `json:"name"`
	Prose        string       `json:"prose,omitempty"`
	PluginSetup  string       `json:"plugin_setup,omitempty"`
	NodesProse   string       `json:"nodes_prose,omitempty"`
	EventsProse  string       `json:"events_prose,omitempty"`
	Nodes        []Node       `json:"nodes,omitempty"`
	Events       []Event      `json:"events,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`
	Configs      []Config     `json:"configs,omitempty"`
	Proxies      []Proxy      `json:"proxies,omitempty"`
	Functions    []Function   `json:"functions,omitempty"`
	Stores       []Store      `json:"stores,omitempty"`
}

// Empty reports that the entry defines nothing.
func (e Entry) Empty() bool {
	return len(e.Nodes)+len(e.Events)+len(e.Capabilities)+len(e.Configs)+
		len(e.Proxies)+len(e.Functions)+len(e.Stores) == 0 && e.Prose == "" && e.PluginSetup == ""
}

// Build returns the dump of the core and the plugins: the core first, then
// the plugins by name. It reads definitions only (Offline with no config).
func Build(coreDefs core.Definitions, plugins []plugin.Plugin) (Dump, error) {
	d := Dump{Version: Version}
	e, err := entryOf(CoreName, coreDefs)
	if err != nil {
		return Dump{}, err
	}
	d.Entries = append(d.Entries, e)
	ps := append([]plugin.Plugin(nil), plugins...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name() < ps[j].Name() })
	for _, p := range ps {
		if p.Name() == CoreName {
			return Dump{}, fmt.Errorf("plugin name %q is reserved", CoreName)
		}
		e, err := entryOf(p.Name(), p.Offline(nil).Definitions)
		if err != nil {
			return Dump{}, err
		}
		d.Entries = append(d.Entries, e)
	}
	return d, nil
}

func prose(f func() string) string {
	if f == nil {
		return ""
	}
	return f()
}

func entryOf(name string, defs core.Definitions) (Entry, error) {
	e := Entry{Name: name, Prose: prose(defs.Prose), PluginSetup: prose(defs.PluginSetup), NodesProse: prose(defs.NodesProse), EventsProse: prose(defs.EventsProse)}
	for _, n := range defs.Nodes {
		e.Nodes = append(e.Nodes, Node{n, prose(n.Prose)})
	}
	for _, v := range defs.Events {
		e.Events = append(e.Events, Event{v, prose(v.Prose)})
	}
	for _, c := range defs.Capabilities {
		e.Capabilities = append(e.Capabilities, Capability{c, prose(c.Prose)})
	}
	for _, c := range defs.Configs {
		keys := c.Keys
		if c.Struct != nil {
			var err error
			if keys, err = core.KeysOf(c.Struct); err != nil {
				return Entry{}, fmt.Errorf("%s: config %s %s: %w", name, c.File, c.Path, err)
			}
		}
		e.Configs = append(e.Configs, Config{c, keys, prose(c.Prose)})
	}
	for _, p := range defs.Proxies {
		e.Proxies = append(e.Proxies, Proxy{p, prose(p.Prose)})
	}
	for _, f := range defs.Functions {
		e.Functions = append(e.Functions, Function{f, prose(f.Prose)})
	}
	for _, s := range defs.Stores {
		e.Stores = append(e.Stores, Store{s, prose(s.Prose)})
	}
	sort.Slice(e.Nodes, func(i, j int) bool { return e.Nodes[i].Type < e.Nodes[j].Type })
	sort.Slice(e.Events, func(i, j int) bool { return e.Events[i].Type < e.Events[j].Type })
	sort.Slice(e.Capabilities, func(i, j int) bool { return e.Capabilities[i].Name < e.Capabilities[j].Name })
	sort.Slice(e.Configs, func(i, j int) bool { return configName(e.Configs[i]) < configName(e.Configs[j]) })
	sort.Slice(e.Proxies, func(i, j int) bool { return e.Proxies[i].Name < e.Proxies[j].Name })
	sort.Slice(e.Functions, func(i, j int) bool { return e.Functions[i].Name < e.Functions[j].Name })
	sort.Slice(e.Stores, func(i, j int) bool { return e.Stores[i].Name < e.Stores[j].Name })
	return e, nil
}
