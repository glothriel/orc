package jira_test

import (
	"context"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// yamlDecoder strictly decodes a YAML document, like cmd/orc.
type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func newResolver(t *testing.T, e *env) *secret.Resolver {
	return secret.NewResolver(e.clock)
}

func TestPluginContract(t *testing.T) {
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	e := newEnv(t)
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)},
		yamlDecoder("{base_url: "+e.fj.Server().URL+", email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN'}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, jira.Plugin(), built)
	require.Contains(t, built.NodeTypes, "jira.comment")
	require.Equal(t, 120*time.Second, built.PollInterval)
}

const refs = "email: 'env:ORC_TEST_SET', token: 'env:ORC_TEST_SET'"

func TestPluginConfigErrors(t *testing.T) {
	for _, tc := range []struct{ name, cfg, want string }{
		{"url", "{}", "plugins.jira.base_url is required"},
		{"email", "{base_url: https://x.example}", "plugins.jira.email is required"},
		{"token", "{base_url: https://x.example, email: 'env:ORC_TEST_SET'}", "plugins.jira.token is required"},
		{"poll interval", "{base_url: https://x.example, " + refs + ", poll_interval: -1s}", "plugins.jira.poll_interval"},
		{"removed projects", "{base_url: https://x.example, " + refs + ", projects: {ABC: [org/api]}}", "plugins.jira.projects was removed (see docs/migrations/v0.20.0.md)"},
		{"unknown key", "{base_url: https://x.example, nope: 1}", "nope"},
		{"old key", "{base_url: https://x.example, email_env: A, token_env: B}", "email_env"},
		{"bare name", "{base_url: https://x.example, email: JIRA_EMAIL, token: 'env:T'}", "plugins.jira.email"},
		{"unconfigured store", "{base_url: https://x.example, email: 'env:E', token: 'op:v/i/f'}", "plugins.jira.token"},
		{"relative base_url", "{base_url: x, " + refs + "}", `config: plugins.jira.base_url: "x" is not an absolute URL`},
		{"relative api_url", "{base_url: https://x.example, api_url: /rest, " + refs + "}", `config: plugins.jira.api_url: "/rest" is not an absolute URL`},
		{"bare hook", "{base_url: https://x.example, " + refs + ", webhook_token: HOOK}", "plugins.jira.webhook_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := jira.Plugin().Check(yamlDecoder(tc.cfg), secret.NewChecker([]string{"op"}, nil))
			require.ErrorContains(t, err, tc.want)
		})
	}
	require.NoError(t, jira.Plugin().Check(yamlDecoder("{base_url: https://x.example, "+refs+", webhook_token: 'env:H'}"), secret.NewChecker(nil, nil)))
}

func TestPluginResolvesAtUse(t *testing.T) {
	e := newEnv(t)
	// Building reads nothing: the variables are unset.
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)},
		yamlDecoder("{base_url: "+e.fj.Server().URL+", email: 'env:ORC_LAZY_EMAIL', token: 'env:ORC_LAZY_TOKEN', webhook_token: 'env:ORC_LAZY_HOOK'}"))
	require.NoError(t, err)
	src := built.Source.(*jira.Source)
	ctx := context.Background()

	_, _, err = src.Changed(ctx, core.PollCursor{})
	require.ErrorContains(t, err, "jira email")
	require.ErrorContains(t, err, "ORC_LAZY_EMAIL")

	_, err = src.Webhook(ctx, map[string][]string{jira.HookTokenHeader: {"h1"}}, []byte(`{}`))
	require.ErrorContains(t, err, "jira webhook_token")

	t.Setenv("ORC_LAZY_EMAIL", "me@x")
	t.Setenv("ORC_LAZY_TOKEN", "tok")
	t.Setenv("ORC_LAZY_HOOK", "h1")
	_, _, err = src.Changed(ctx, core.PollCursor{})
	require.NoError(t, err)
	_, err = src.Webhook(ctx, map[string][]string{jira.HookTokenHeader: {"h1"}}, []byte(`{}`))
	require.NoError(t, err)

	// A rotated value is read at the next use (env is not cached).
	t.Setenv("ORC_LAZY_HOOK", "h2")
	_, err = src.Webhook(ctx, map[string][]string{jira.HookTokenHeader: {"h1"}}, []byte(`{}`))
	require.ErrorIs(t, err, core.ErrUnauthorized)
	_, err = src.Webhook(ctx, map[string][]string{jira.HookTokenHeader: {"h2"}}, []byte(`{}`))
	require.NoError(t, err)
}

func TestPluginBuildURLs(t *testing.T) {
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	e := newEnv(t)
	deps := plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)}
	_, err := jira.Plugin().Build(deps, yamlDecoder("{base_url: x, email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN'}"))
	require.ErrorContains(t, err, "config: plugins.jira.base_url")
	_, err = jira.Plugin().Build(deps, yamlDecoder("{base_url: https://x.example, api_url: x, email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN'}"))
	require.ErrorContains(t, err, "config: plugins.jira.api_url")

	built, err := jira.Plugin().Build(deps, yamlDecoder("{base_url: 'https://acme.atlassian.net', api_url: 'https://api.atlassian.com/ex/jira/abc', email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN'}"))
	require.NoError(t, err)
	link, ok := built.Linkers[0].SubjectLink("jira:ABC-1")
	require.True(t, ok)
	require.Equal(t, "https://acme.atlassian.net/browse/ABC-1", link.URL)
}
