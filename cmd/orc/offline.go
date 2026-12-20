package main

import (
	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/expr"
	"orc/internal/wftest"
)

// offline is the setup of `orc validate` without --config and of `orc test`:
// every plugin node type and event type registered, no network, config or
// control plane.
type offline struct {
	d          deps
	hint       func(nodeType string) string
	eventTypes []string
}

// newOffline returns the offline setup over newDeps().
func newOffline() offline {
	return offline{
		d:          newDeps(),
		hint:       unknownTypeHint(newPluginRegistry(nil), nil),
		eventTypes: offlineEventTypes(newPluginRegistry(nil), nil, nil),
	}
}

// loader returns a loader over types with the setup's hint and event types.
func (o offline) loader(types core.Lookup[core.NodeType]) *dsl.Loader {
	return dsl.NewLoader(types, expr.New(0)).WithUnknownTypeHint(o.hint).WithEventTypes(o.eventTypes)
}

// types is the node types factory of a workflow test session: it builds the
// types over the stores of the session.
func (o offline) types(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
	d := o.d
	d.maps, d.defs = maps, defs
	return newNodeTypes(d)
}

// testTypes is the factory as a wftest.TypesFactory.
func (o offline) testTypes() wftest.TypesFactory { return o.types }

// testLoader returns the loader of `orc test`: the node types over throwaway
// in-memory stores.
func (o offline) testLoader() (*dsl.Loader, error) {
	types, err := newNodeTypes(o.d)
	if err != nil {
		return nil, err
	}
	return o.loader(types), nil
}

// applyConfig narrows the setup to the plugins cfg configures, with their
// extensions and script plugins, and returns their names.
func (o *offline) applyConfig(cfg cpConfig) []string {
	names := make([]string, 0, len(cfg.Plugins))
	for n := range cfg.Plugins {
		names = append(names, n)
	}
	reg := newPluginRegistry(cfg.script)
	o.d.plugins = offlineNodeTypes(reg, cfg.Plugins, names)
	o.hint = unknownTypeHint(reg, cfg.Plugins)
	o.eventTypes = offlineEventTypes(reg, cfg.Plugins, names)
	return names
}
