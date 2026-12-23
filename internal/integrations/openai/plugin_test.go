package openai_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/openai"
	"orc/internal/plugin"
	"orc/internal/secret"
)

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func build(t *testing.T, cfg string) plugin.Contribution {
	t.Helper()
	built, err := openai.Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(nil)}, yamlDecoder(cfg))
	require.NoError(t, err)
	return built
}

func TestPluginContract(t *testing.T) {
	plugin.TestPlugin(t, openai.Plugin(), build(t, "{api_key: 'env:ORC_T7_KEY'}"))
}

func TestCheck(t *testing.T) {
	chk := secret.NewChecker(nil, nil)
	for cfg, want := range map[string]string{
		"{}":                          "api_key is required",
		"{api_key: KEY}":              "plugins.openai.api_key",
		"{api_key: 'env:A', nope: 1}": "nope",
		"{oauth_token: 'env:A'}":      "oauth_token",
	} {
		require.ErrorContains(t, openai.Plugin().Check(yamlDecoder(cfg), chk), want, cfg)
	}
	require.NoError(t, openai.Plugin().Check(yamlDecoder("{api_key: 'env:B'}"), chk))
}

func prepare(t *testing.T, cfg string) (*http.Request, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://gateway/v1/messages", nil)
	req.Header.Set("X-Api-Key", "job-token")
	req.Header.Set("Authorization", "Bearer job-token")
	err := build(t, cfg).Proxies["openai"].Prepare(context.Background(), "e", core.JobGrant{}, req)
	return req, err
}

func TestPrepare(t *testing.T) {
	t.Setenv("ORC_T7_KEY", "sk-real")
	req, err := prepare(t, "{api_key: 'env:ORC_T7_KEY'}")
	require.NoError(t, err)
	require.Equal(t, "Bearer sk-real", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("X-Api-Key"))
	require.Equal(t, "https://api.openai.com/v1/messages", req.URL.String())
	require.Equal(t, "api.openai.com", req.Host)
}

func TestPrepareSecretFailure(t *testing.T) {
	_, err := prepare(t, "{api_key: 'env:ORC_T7_UNSET'}")
	require.ErrorIs(t, err, cp.ErrScript)
}

func TestSandboxAndAccess(t *testing.T) {
	px, err := openai.Plugin().(plugin.SandboxPlugin).SandboxProxies(nil)
	require.NoError(t, err)
	require.Len(t, px, 1)
	env, err := px[0].Env("http://127.0.0.1:9", "tok")
	require.NoError(t, err)
	require.Equal(t, []string{"api.openai.com"}, px[0].Hosts)
	require.Equal(t, map[string]string{"OPENAI_API_KEY": "orc-sandbox"}, env)

	eg := openai.Plugin().(plugin.AccessPlugin)
	require.NoError(t, eg.CheckAccess(nil, "openai", nil))
	require.NoError(t, eg.CheckAccess(nil, "openai", map[string]any{}))
	require.ErrorContains(t, eg.CheckAccess(nil, "openai", map[string]any{"x": 1}), "no settings")
	require.Error(t, eg.CheckAccess(nil, "anthropic", nil))
}
