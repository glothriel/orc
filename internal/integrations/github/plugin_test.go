package github_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/github"
	"orc/internal/plugin"
)

// yamlDecoder strictly decodes a YAML document, like cmd/orc.
type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func TestPluginContract(t *testing.T) {
	t.Setenv("GH_TOK", "t")
	e := newEnv(t)
	built, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token_env: GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, github.Plugin(), built)
	require.NotNil(t, built.GitHost)
	require.Equal(t, []string{"org/api"}, built.GitHost.Repos)
	require.Contains(t, built.EgressKinds, "github:actions")
	require.Contains(t, built.NodeTypes, "github.pr")
	require.Contains(t, built.ScriptFunctions, "github.token")
	require.Empty(t, github.Plugin().Offline().ScriptFunctions)
	require.True(t, github.Plugin().Offline().HasGitHost)
}

func TestPluginConfigErrors(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	for _, tc := range []struct{ name, cfg, want string }{
		{"token missing", "{}", "plugins.github needs a credential"},
		{"token unset", "{token_env: ORC_TEST_EMPTY}", "environment variable ORC_TEST_EMPTY is not set"},
		{"secret unset", "{token_env: ORC_TEST_SET, webhook_secret_env: ORC_TEST_EMPTY}", "plugins.github.webhook_secret_env"},
		{"poll interval", "{token_env: ORC_TEST_SET, poll_interval: soon}", "plugins.github.poll_interval"},
		{"app and token", "{token_env: ORC_TEST_SET, app_id_env: ORC_TEST_SET, private_key_env: ORC_TEST_SET}", "mutually exclusive"},
		{"token and id only", "{token_env: ORC_TEST_SET, app_id_env: ORC_TEST_SET}", "mutually exclusive"},
		{"id only", "{app_id_env: ORC_TEST_SET}", "app_id_env and plugins.github.private_key_env must be set together"},
		{"key only", "{private_key_env: ORC_TEST_SET}", "must be set together"},
		{"app without repos", "{app_id_env: ORC_TEST_SET, private_key_env: ORC_TEST_SET}", "plugins.github.app_id_env needs plugins.github.repos"},
		{"app id unset", "{app_id_env: ORC_TEST_EMPTY, private_key_env: ORC_TEST_SET, repos: [o/r]}", "plugins.github.app_id_env: environment variable ORC_TEST_EMPTY"},
		{"app key unset", "{app_id_env: ORC_TEST_SET, private_key_env: ORC_TEST_EMPTY, repos: [o/r]}", "plugins.github.private_key_env: environment variable ORC_TEST_EMPTY"},
		{"app id not numeric", "{app_id_env: ORC_TEST_SET, private_key_env: ORC_TEST_SET, repos: [o/r]}", "plugins.github.app_id_env (ORC_TEST_SET)"},
		{"bad repo", `{token_env: ORC_TEST_SET, repos: ["*/x"]}`, `plugins.github.repos: repository "*/x"`},
		{"permission", "{token_env: ORC_TEST_SET, trusted: {permission: owner}}", `plugins.github.trusted.permission: "owner"`},
		{"delete branch bare star", "{token_env: ORC_TEST_SET, delete_branches: ['*']}", "plugins.github.delete_branches"},
		{"delete branch no slash", "{token_env: ORC_TEST_SET, delete_branches: ['orc*']}", "plugins.github.delete_branches"},
		{"delete branch empty", "{token_env: ORC_TEST_SET, delete_branches: ['']}", "plugins.github.delete_branches"},
		{"unknown key", "{token_env: ORC_TEST_SET, nope: 1}", "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder(tc.cfg))
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder("{token_env: ORC_TEST_SET, trusted: {logins: [alice], permission: maintain}}"))
	require.NoError(t, err)
}

func TestPluginEnsuresLabels(t *testing.T) {
	t.Setenv("GH_TOK", "tok")
	ctx := context.Background()
	defs := []core.Workflow{{Name: "a", Labels: []string{"x", "y"}}, {Name: "b", Labels: []string{"y", "z"}}, {Name: "c"}}
	build := func(t *testing.T, logger *slog.Logger) (*env, plugin.Contribution) {
		e := newEnv(t)
		c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Logger: logger}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token_env: GH_TOK, repos: [org/api]}"))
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

func TestActionsKind(t *testing.T) {
	t.Setenv("GH_TOK", "tok")
	c, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder("{token_env: GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	build := c.EgressKinds["github:actions"]

	up, err := build(yamlDecoder("{}"))
	require.NoError(t, err)
	a, ok := up.(cp.ActionsUpstream)
	require.True(t, ok)
	require.Equal(t, "https://api.github.com", a.Base.String())
	require.Equal(t, []string{"org/api"}, a.Repos)

	up, err = build(yamlDecoder("{url: 'https://ghe.example/api', repos: ['org/*']}"))
	require.NoError(t, err)
	a, _ = up.(cp.ActionsUpstream)
	require.Equal(t, "https://ghe.example/api", a.Base.String())
	require.Equal(t, []string{"org/*"}, a.Repos)

	_, err = build(yamlDecoder("{repos: [bad]}"))
	require.ErrorContains(t, err, "repos")
	_, err = build(yamlDecoder("{url: nope}"))
	require.ErrorContains(t, err, "url")
	_, err = build(yamlDecoder("{push_branches: [a]}"))
	require.ErrorContains(t, err, "push_branches")

	noRepos, err := github.Plugin().Build(plugin.PluginDeps{}, yamlDecoder("{token_env: GH_TOK}"))
	require.NoError(t, err)
	_, err = noRepos.EgressKinds["github:actions"](yamlDecoder("{}"))
	require.ErrorContains(t, err, "no repositories")
}

func TestEdgeCapabilities(t *testing.T) {
	ep, ok := github.Plugin().(plugin.EdgePlugin)
	require.True(t, ok)
	caps := ep.Capabilities(nil)
	require.Len(t, caps, 1)
	require.Equal(t, "github.ci-logs", caps[0].Name())
}

func TestTokenFunction(t *testing.T) {
	t.Setenv("GH_TOK", "secret-pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token_env: GH_TOK, repos: [org/api]}"))
	require.NoError(t, err)
	got, err := c.ScriptFunctions["github.token"](context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, "secret-pat", got)
}
