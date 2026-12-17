package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckPluginsStatic(t *testing.T) {
	reg := newPluginRegistry(nil)
	bad := map[string]any{"github": map[string]any{"token": "env:X", "repos": []any{"*/x"}}}
	require.Error(t, checkPlugins(reg, bad))
	bad = map[string]any{"github": map[string]any{"token": "env:X", "trusted": map[string]any{"permission": "owner"}}}
	require.Error(t, checkPlugins(reg, bad))
	bad = map[string]any{"github": map[string]any{"token": "env:X", "repo": []any{}}}
	require.Error(t, checkPlugins(reg, bad))
	ok := map[string]any{"github": map[string]any{"token": "env:UNSET_X", "repos": []any{"o/r"}}}
	require.NoError(t, checkPlugins(reg, ok))
}

func writeScriptConfig(t *testing.T, plugins map[string]string, plugCfg string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "plugins"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "workflows"), 0o755))
	for n, src := range plugins {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plugins", n), []byte(src), 0o600))
	}
	path := filepath.Join(dir, "orc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("workflows_dir: workflows\n"+plugCfg), 0o600))
	return path
}

const demoPlugin = `export const configSchema = {type: "object", additionalProperties: false, required: ["key"],
  properties: {key: {type: "string", format: "ref"}, n: {type: "integer", default: 3}}};
export const eventTypes = {ping: {summary: "A ping."}};`

func TestScriptPluginConfig(t *testing.T) {
	path := writeScriptConfig(t, map[string]string{"demo.js": demoPlugin}, "plugins:\n  demo:\n    key: env:DEMO_KEY\n")
	cfg, err := loadCPConfig(path)
	require.NoError(t, err)
	require.NoError(t, checkPluginNames(newPluginRegistry(cfg.script), cfg.Plugins))
	require.Equal(t, []string{"demo.ping"}, offlineEventTypes(newPluginRegistry(cfg.script), cfg.Plugins, []string{"demo"}))

	for name, plugCfg := range map[string]string{
		"unknown key": "plugins:\n  demo:\n    key: env:K\n    extra: 1\n",
		"bad ref":     "plugins:\n  demo:\n    key: nostore:K\n",
		"missing key": "plugins:\n  demo: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadCPConfig(writeScriptConfig(t, map[string]string{"demo.js": demoPlugin}, plugCfg))
			require.ErrorContains(t, err, "plugins.demo")
		})
	}
}

func TestScriptPluginNameCollisions(t *testing.T) {
	for _, name := range []string{"github", "jira", "webhook", "git", "chat", "repos", "env"} {
		t.Run(name, func(t *testing.T) {
			_, err := loadCPConfig(writeScriptConfig(t, map[string]string{name + ".js": "export const eventTypes = {};"}, ""))
			require.ErrorContains(t, err, `"`+name+`"`)
		})
	}
}

func TestScriptPluginsDirMissing(t *testing.T) {
	path := writeScriptConfig(t, nil, "")
	require.NoError(t, os.Remove(filepath.Join(filepath.Dir(path), "plugins")))
	cfg, err := loadCPConfig(path)
	require.NoError(t, err)
	require.Empty(t, cfg.script)
}
