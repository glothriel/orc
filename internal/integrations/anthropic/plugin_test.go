package anthropic_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/anthropic"
	"orc/internal/plugin"
	"orc/internal/secret"
)

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func build(t *testing.T, cfg string) plugin.Contribution {
	t.Helper()
	built, err := anthropic.Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(nil)}, yamlDecoder(cfg))
	require.NoError(t, err)
	return built
}

func TestPluginContract(t *testing.T) {
	plugin.TestPlugin(t, anthropic.Plugin(), build(t, "{api_key: 'env:ORC_T7_KEY'}"))
}

func TestCheck(t *testing.T) {
	chk := secret.NewChecker(nil, nil)
	for cfg, want := range map[string]string{
		"{}": "exactly one",
		"{api_key: 'env:A', oauth_token: 'env:B'}": "exactly one",
		"{api_key: KEY}":              "plugins.anthropic.api_key",
		"{oauth_token: KEY}":          "plugins.anthropic.oauth_token",
		"{api_key: 'env:A', nope: 1}": "nope",
	} {
		require.ErrorContains(t, anthropic.Plugin().Check(yamlDecoder(cfg), chk), want, cfg)
	}
	require.NoError(t, anthropic.Plugin().Check(yamlDecoder("{oauth_token: 'env:B'}"), chk))
}

func prepare(t *testing.T, cfg string) (*http.Request, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://gateway/v1/messages", nil)
	req.Header.Set("X-Api-Key", "job-token")
	req.Header.Set("Authorization", "Bearer job-token")
	err := build(t, cfg).Proxies["anthropic"].Prepare(context.Background(), "e", core.JobGrant{}, req)
	return req, err
}

func TestPrepareAPIKey(t *testing.T) {
	t.Setenv("ORC_T7_KEY", "sk-real")
	req, err := prepare(t, "{api_key: 'env:ORC_T7_KEY'}")
	require.NoError(t, err)
	require.Equal(t, "sk-real", req.Header.Get("X-Api-Key"))
	require.Empty(t, req.Header.Get("Authorization"))
	require.Equal(t, "https://api.anthropic.com/v1/messages", req.URL.String())
	require.Equal(t, "api.anthropic.com", req.Host)
}

func TestPrepareOAuth(t *testing.T) {
	t.Setenv("ORC_T7_OAUTH", "oat")
	req, err := prepare(t, "{oauth_token: 'env:ORC_T7_OAUTH'}")
	require.NoError(t, err)
	require.Equal(t, "Bearer oat", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("X-Api-Key"))
}

func TestPrepareSecretFailure(t *testing.T) {
	_, err := prepare(t, "{api_key: 'env:ORC_T7_UNSET'}")
	require.ErrorIs(t, err, cp.ErrScript)
}

func TestSandboxAndAccess(t *testing.T) {
	px, err := anthropic.Plugin().(plugin.SandboxPlugin).SandboxProxies(nil)
	require.NoError(t, err)
	require.Len(t, px, 1)
	env, err := px[0].Env("http://127.0.0.1:9", "tok")
	require.NoError(t, err)
	require.Equal(t, []string{"api.anthropic.com"}, px[0].Hosts)
	require.Equal(t, map[string]string{"ANTHROPIC_API_KEY": "orc-sandbox"}, env)

	eg := anthropic.Plugin().(plugin.AccessPlugin)
	require.NoError(t, eg.CheckAccess(nil, "anthropic", nil))
	require.NoError(t, eg.CheckAccess(nil, "anthropic", map[string]any{}))
	require.ErrorContains(t, eg.CheckAccess(nil, "anthropic", map[string]any{"x": 1}), "no settings")
	require.Error(t, eg.CheckAccess(nil, "openai", nil))
}
