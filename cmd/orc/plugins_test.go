package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckPluginsStatic(t *testing.T) {
	reg := newPluginRegistry()
	bad := map[string]any{"github": map[string]any{"token": "env:X", "repos": []any{"*/x"}}}
	require.Error(t, checkPlugins(reg, bad))
	bad = map[string]any{"github": map[string]any{"token": "env:X", "trusted": map[string]any{"permission": "owner"}}}
	require.Error(t, checkPlugins(reg, bad))
	bad = map[string]any{"github": map[string]any{"token": "env:X", "repo": []any{}}}
	require.Error(t, checkPlugins(reg, bad))
	ok := map[string]any{"github": map[string]any{"token": "env:UNSET_X", "repos": []any{"o/r"}}}
	require.NoError(t, checkPlugins(reg, ok))
}
