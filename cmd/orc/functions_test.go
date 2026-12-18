package main

import (
	"strings"
	"testing"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/secret"
	"orc/internal/sys"
)

func TestBuildPluginsRegistersOfferedFunctions(t *testing.T) {
	deps := plugin.PluginDeps{Clock: sys.NewClock(), Secrets: secret.NewResolver(sys.NewClock()), Functions: plugin.NewFunctionPool()}
	reg := newPluginRegistry(nil)
	built, err := buildPlugins(reg, map[string]any{"oci": map[string]any{}}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(built["oci"].ScriptFunctions) == 0 {
		t.Fatal("oci contributes no script function; the test needs one")
	}
	for n := range built["oci"].ScriptFunctions {
		if _, ok := deps.Functions.Lookup(n); ok {
			t.Errorf("%s is not offered to script plugins but is in the pool", n)
		}
	}
}

// stubPlugin offers and uses script functions in Offline only.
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
		c.Definitions.Functions = append(c.Definitions.Functions, core.FunctionDef{Name: n, ForScriptPlugins: true})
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
