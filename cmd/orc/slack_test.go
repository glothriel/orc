package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/sys"
)

func TestSlackPluginWiring(t *testing.T) {
	clock := sys.NewClock()
	slackNodeTypes := func(t *testing.T, d deps) bool {
		types, err := newNodeTypes(d)
		require.NoError(t, err)
		_, ok := types.Get("slack.reply")
		_, ok2 := types.Get("slack.create_thread")
		_, ok3 := types.Get("slack.react")
		require.Equal(t, ok, ok2)
		require.Equal(t, ok, ok3)
		return ok
	}
	t.Run("without the section nothing is registered", func(t *testing.T) {
		ints, err := newIntegrations(cpConfig{}, clock, nil)
		require.NoError(t, err)
		require.Empty(t, ints.sources.Names())
		require.Empty(t, ints.linkers)
		require.False(t, slackNodeTypes(t, deps{plugins: ints.pluginTypes}))
	})
	t.Run("unset env is not read at build", func(t *testing.T) {
		t.Setenv("SLACK_TOK", "")
		t.Setenv("SLACK_SECRET", "s")
		cfg := cpConfig{Plugins: map[string]any{"slack": map[string]any{"bot_token": "env:SLACK_TOK", "signing_secret": "env:SLACK_SECRET"}}}
		_, err := newIntegrations(cfg, clock, nil)
		require.NoError(t, err)
		cfg.Plugins["slack"] = map[string]any{"signing_secret": "env:SLACK_SECRET"}
		_, err = newIntegrations(cfg, clock, nil)
		require.ErrorContains(t, err, "plugins.slack.bot_token is required")
	})
	t.Run("unknown key", func(t *testing.T) {
		cfg := cpConfig{Plugins: map[string]any{"slack": map[string]any{"nope": 1}}}
		_, err := newIntegrations(cfg, clock, nil)
		require.ErrorContains(t, err, "plugins.slack")
	})
	t.Run("with the section", func(t *testing.T) {
		t.Setenv("SLACK_TOK", "xoxb-1")
		t.Setenv("SLACK_SECRET", "s")
		cfg := cpConfig{Plugins: map[string]any{"slack": map[string]any{"bot_token": "env:SLACK_TOK", "signing_secret": "env:SLACK_SECRET"}}}
		ints, err := newIntegrations(cfg, clock, nil)
		require.NoError(t, err)
		_, ok := ints.sources.Get("slack")
		require.True(t, ok)
		_, ok = ints.differs.Get("slack")
		require.True(t, ok)
		require.Len(t, ints.linkers, 1)
		require.True(t, slackNodeTypes(t, deps{plugins: ints.pluginTypes}))
		rt := newEventsRuntime(nil, nil, nil, ints, nil, nil, clock, nil)
		require.Empty(t, rt.pollers, "Slack has no poller")
	})
}

func TestPluginConfigFile(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(p, []byte("workflows_dir: d\n"+body), 0o600))
		return p
	}
	_, err := loadCPConfig(write("slack: { bot_token: \"env:X\" }\n"))
	require.ErrorContains(t, err, "slack", "top-level slack is a config error")
	_, err = loadCPConfig(write("plugins:\n  nope: {}\n"))
	require.ErrorContains(t, err, `unknown plugin "nope"`)
	require.ErrorContains(t, err, "slack", "lists the bundled names")
	_, err = loadCPConfig(write("plugins:\n  slack: { bot_token: \"env:X\" }\n"))
	require.ErrorContains(t, err, "plugins.slack.signing_secret is required")
	_, err = loadCPConfig(write("plugins:\n  slack: { bot_token: \"X\", signing_secret: \"env:Y\" }\n"))
	require.ErrorContains(t, err, "plugins.slack.bot_token")
	_, err = loadCPConfig(write("plugins:\n  slack: { bot_token: \"env:X\", signing_secret: \"env:Y\" }\n"))
	require.NoError(t, err)
}
