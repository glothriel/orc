package main

import (
	"testing"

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
