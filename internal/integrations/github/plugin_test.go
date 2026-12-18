package github_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// yamlDecoder strictly decodes a YAML document, like cmd/orc.
type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func TestPluginContract(t *testing.T) {
	t.Setenv("GH_TOK", "t")
	e := newEnv(t)
	built, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, github.Plugin(), built)
	require.NotNil(t, built.GitHost)
	require.Equal(t, []string{"org/api"}, built.GitHost.Repos)
	require.Contains(t, built.NodeTypes, "github.pr")
	require.Contains(t, built.ScriptFunctions, "github.token")
	require.Empty(t, github.Plugin().Offline(nil).ScriptFunctions)
	require.True(t, github.Plugin().Offline(nil).HasGitHost)
}

func TestPluginConfigErrors(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	for _, tc := range []struct{ name, cfg, want string }{
		{"token missing", "{}", "plugins.github needs a credential"},
		{"poll interval", "{token: env:ORC_TEST_SET, poll_interval: soon}", "plugins.github.poll_interval"},
		{"app and token", "{token: env:ORC_TEST_SET, app_id: env:ORC_TEST_SET, private_key: env:ORC_TEST_SET}", "mutually exclusive"},
		{"token and id only", "{token: env:ORC_TEST_SET, app_id: env:ORC_TEST_SET}", "mutually exclusive"},
		{"id only", "{app_id: env:ORC_TEST_SET}", "app_id and plugins.github.private_key must be set together"},
		{"key only", "{private_key: env:ORC_TEST_SET}", "must be set together"},
		{"app without repos", "{app_id: env:ORC_TEST_SET, private_key: env:ORC_TEST_SET}", "plugins.github.app_id needs plugins.github.repos"},
		{"old key", "{token_env: ORC_TEST_SET}", "token_env"},
		{"bad repo", `{token: env:ORC_TEST_SET, repos: ["*/x"]}`, `plugins.github.repos: repository "*/x"`},
		{"permission", "{token: env:ORC_TEST_SET, trusted: {permission: owner}}", `plugins.github.trusted.permission: "owner"`},
		{"delete branch bare star", "{token: env:ORC_TEST_SET, delete_branches: ['*']}", "plugins.github.delete_branches"},
		{"delete branch no slash", "{token: env:ORC_TEST_SET, delete_branches: ['orc*']}", "plugins.github.delete_branches"},
		{"delete branch empty", "{token: env:ORC_TEST_SET, delete_branches: ['']}", "plugins.github.delete_branches"},
		{"unknown key", "{token: env:ORC_TEST_SET, nope: 1}", "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder(tc.cfg))
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder("{token: env:ORC_TEST_SET, trusted: {logins: [alice], permission: maintain}}"))
	require.NoError(t, err)
}

func TestPluginEnsuresLabels(t *testing.T) {
	t.Setenv("GH_TOK", "tok")
	ctx := context.Background()
	defs := []core.Workflow{{Name: "a", Labels: []string{"x", "y"}}, {Name: "b", Labels: []string{"y", "z"}}, {Name: "c"}}
	build := func(t *testing.T, logger *slog.Logger) (*env, plugin.Contribution) {
		e := newEnv(t)
		c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Logger: logger}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/api]}"))
		require.NoError(t, err)
		return e, c
	}

	t.Run("union created once", func(t *testing.T) {
		e, c := build(t, slog.New(slog.DiscardHandler))
		c.OnWorkflows(ctx, defs)
		c.OnWorkflows(ctx, defs)
		require.Len(t, e.gh.Labels("org/api"), 3)
	})

	t.Run("failure warns", func(t *testing.T) {
		var buf bytes.Buffer
		e, c := build(t, slog.New(slog.NewTextHandler(&buf, nil)))
		e.gh.DenyLabels("org/api")
		c.OnWorkflows(ctx, defs)
		require.Contains(t, buf.String(), "level=WARN")
		require.Contains(t, buf.String(), "installing labels failed")
	})

	t.Run("no labels makes no call", func(t *testing.T) {
		e, c := build(t, slog.New(slog.DiscardHandler))
		e.gh.DenyLabels("org/api")
		c.OnWorkflows(ctx, []core.Workflow{{Name: "a"}})
	})
}

func TestWorkerCapabilities(t *testing.T) {
	ep, ok := github.Plugin().(plugin.WorkerPlugin)
	require.True(t, ok)
	got, err := ep.Capabilities(nil, yamlDecoder("{}"))
	require.NoError(t, err)
	require.Len(t, got.Capabilities, 1)
	require.Equal(t, "github.workflow-run-logs", got.Capabilities[0].Name())
	require.Equal(t, []string{"github-actions"}, got.Proxies)
	_, err = ep.Capabilities(nil, yamlDecoder("{ci_logs_proxy: gh-logs}"))
	require.Error(t, err, "ci_logs_proxy is removed")
	_, err = ep.Capabilities(nil, yamlDecoder("{bogus: 1}"))
	require.Error(t, err)
}

func TestTokenFunction(t *testing.T) {
	t.Setenv("GH_TOK", "secret-pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	got, err := c.ScriptFunctions["github.token"](context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, "secret-pat", got)
}

func TestPluginCheckRefs(t *testing.T) {
	refs := secret.NewChecker([]string{"op"}, nil)
	for _, tc := range []struct{ name, cfg, want string }{
		{"bare token", "{token: GH}", "plugins.github.token"},
		{"bare secret", "{token: env:GH, webhook_secret: S}", "plugins.github.webhook_secret"},
		{"bare app id", "{app_id: 1, private_key: env:K, repos: [o/r]}", "plugins.github.app_id"},
		{"unconfigured store", "{token: 'op:v/i/f'}", `needs plugins.op`},
		{"unknown store", "{token: 'zz:k'}", "unknown store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, github.Plugin().Check(yamlDecoder(tc.cfg), refs), tc.want)
		})
	}
	require.NoError(t, github.Plugin().Check(yamlDecoder("{token: env:GH, webhook_secret: env:S}"), refs))
}

type mapStore map[string]string

func (m mapStore) Get(_ context.Context, key string) (string, error) {
	if v, ok := m[key]; ok {
		return v, nil
	}
	return "", errors.New("no such key")
}

func TestPluginReadsSecretsAtUse(t *testing.T) {
	e := newEnv(t)
	t.Setenv("GH_TOK", "")
	res := secret.NewResolver(e.clock)
	store := mapStore{"tok": "one"}
	res.Register("fake", store, time.Minute)
	cfg := yamlDecoder("{api_url: " + e.gh.Server().URL + ", token: 'fake:tok', webhook_secret: 'fake:hook', repos: [org/api]}")
	// Building reads nothing: the key "hook" does not exist yet.
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: res}, cfg)
	require.NoError(t, err)
	ctx := context.Background()
	got, err := c.ScriptFunctions["github.token"](ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "one", got)
	// A rotated value is followed after the TTL.
	store["tok"] = "two"
	e.clock.Advance(2 * time.Minute)
	got, err = c.ScriptFunctions["github.token"](ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "two", got)
	// The webhook secret resolves per request; a failing store is an error.
	_, err = c.Source.Webhook(ctx, nil, nil)
	require.ErrorContains(t, err, "github webhook secret")
}

func TestTokenFunctionScope(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GH_TOK", "secret-pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	fn := c.ScriptFunctions["github.token"]
	require.Equal(t, []string{"github.token"}, c.ScriptPluginFunctions)

	for _, arg := range []any{map[string]any{}, map[string]any{"repositories": []any{}, "permissions": map[string]any{}}, nil} {
		got, err := fn(ctx, []any{arg})
		require.NoError(t, err)
		require.Equal(t, "secret-pat", got)
	}
	for _, arg := range []any{
		map[string]any{"repositories": []any{"api"}},
		map[string]any{"permissions": map[string]any{"contents": "read"}},
	} {
		got, err := fn(ctx, []any{arg})
		require.ErrorContains(t, err, "personal access token cannot be narrowed")
		require.Nil(t, got)
	}
}

func TestTokenFunctionInvalidArguments(t *testing.T) {
	t.Setenv("GH_TOK", "secret-pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	fn := c.ScriptFunctions["github.token"]
	for name, args := range map[string][]any{
		"two arguments":     {map[string]any{}, map[string]any{}},
		"not an object":     {"api"},
		"unknown key":       {map[string]any{"repos": []any{"api"}}},
		"repositories type": {map[string]any{"repositories": "api"}},
		"repository type":   {map[string]any{"repositories": []any{1}}},
		"repository owner":  {map[string]any{"repositories": []any{"org/api"}}},
		"permissions type":  {map[string]any{"permissions": []any{"contents"}}},
		"permission level":  {map[string]any{"permissions": map[string]any{"contents": true}}},
	} {
		_, err := fn(context.Background(), args)
		require.ErrorContains(t, err, "github.token", name)
	}
}
