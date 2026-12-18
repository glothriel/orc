package main

import (
	"strings"
	"testing"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// stubPlugin defines and uses script functions in Offline only.
type stubPlugin struct {
	name   string
	offers []string
	uses   []string
}

func (s stubPlugin) Name() string { return s.name }
func (s stubPlugin) Build(plugin.PluginDeps, plugin.Decoder) (plugin.Contribution, error) {
	return plugin.Contribution{}, nil
}
func (s stubPlugin) Offline(plugin.Decoder) plugin.Contribution {
	c := plugin.Contribution{UsedFunctions: s.uses}
	for _, n := range s.offers {
		c.Definitions.Functions = append(c.Definitions.Functions, core.FunctionDef{Name: n})
	}
	return c
}
func (s stubPlugin) Check(plugin.Decoder, *secret.Checker) error { return nil }

func TestCheckUses(t *testing.T) {
	reg := plugin.NewRegistry()
	for _, p := range []plugin.Plugin{
		stubPlugin{name: "prov", offers: []string{"prov.token"}},
		stubPlugin{name: "usera", uses: []string{"prov.token"}},
		stubPlugin{name: "userb", uses: []string{"prov.other"}},
	} {
		if err := reg.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	on := map[string]any{}
	if err := checkUses(reg, map[string]any{"prov": on, "usera": on}); err != nil {
		t.Fatal(err)
	}
	// a plugin that is not configured offers nothing
	if err := checkUses(reg, map[string]any{"usera": on}); err == nil {
		t.Fatal("a function of an unconfigured plugin passed")
	}
	err := checkUses(reg, map[string]any{"prov": on, "userb": on})
	if err == nil || !strings.Contains(err.Error(), `"prov.other"`) {
		t.Fatalf("unoffered function: %v", err)
	}
}
