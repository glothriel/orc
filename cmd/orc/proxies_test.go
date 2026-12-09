package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/cp"
	"orc/internal/plugin"
)

func TestCompileProxies(t *testing.T) {
	ok := proxyConfig{URL: "https://api.example.com/v1", Prepare: `req.headers["X"] = "y";`}
	for _, tc := range []struct {
		name  string
		proxy proxyConfig
		want  string
	}{
		{"no url", proxyConfig{Prepare: ok.Prepare}, "proxies.a.url"},
		{"relative url", proxyConfig{URL: "api.example.com", Prepare: ok.Prepare}, "proxies.a.url"},
		{"no prepare", proxyConfig{URL: ok.URL}, "proxies.a.prepare: a script is required"},
		{"bad script", proxyConfig{URL: ok.URL, Prepare: "req.headers["}, "proxies.a.prepare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := compileProxies(map[string]proxyConfig{"a": tc.proxy})
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err := compileProxies(map[string]proxyConfig{"": ok})
	require.ErrorContains(t, err, "not a proxy name")
	got, err := compileProxies(map[string]proxyConfig{"a": ok})
	require.NoError(t, err)
	require.Equal(t, "api.example.com", got["a"].base.Host)
	got, err = compileProxies(nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestCheckEdgeProxies(t *testing.T) {
	cpCfg := cpConfig{Proxies: map[string]proxyConfig{"git": {}, "openai": {}}}
	var edgeCfg edgeConfig
	edgeCfg.ID = "e1"
	require.NoError(t, checkEdgeProxies(cpCfg, edgeCfg))
	edgeCfg.Sandbox.Proxies = []sandboxProxyConfig{{Name: "git"}, {Name: "anthropic"}}
	err := checkEdgeProxies(cpCfg, edgeCfg)
	require.ErrorContains(t, err, `proxy "anthropic" is not configured on the control plane (proxies: git, openai)`)
	require.ErrorContains(t, checkEdgeProxies(cpConfig{}, edgeCfg), "(proxies: none)")
}

func TestProxiesConfigFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	good := write("good.yaml", "workflows_dir: d\nproxies:\n  git: { url: 'https://github.com', prepare: 'req.path = req.path;' }\n")
	bad := write("bad.yaml", "workflows_dir: d\nproxies:\n  git: { url: 'https://github.com', prepare: 'req.path = (' }\n")
	old := write("old.yaml", "workflows_dir: d\negress:\n  git: { url: 'https://github.com' }\n")
	edgeOK := write("edge-ok.yaml", "id: e\nsandbox: { proxies: [{ name: git }] }\n")
	edgeBad := write("edge-bad.yaml", "id: e\nsandbox: { proxies: [{ name: git }, { name: gitlab }] }\n")
	wf := t.TempDir()
	validate := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"orc", "validate"}, append(args, wf)...), &out, &errOut)
		return code, errOut.String()
	}

	code, out := validate("--config", good, "--edge", edgeOK)
	require.Equal(t, 0, code, out)
	code, out = validate("--config", bad, "--edge", edgeOK)
	require.Equal(t, 1, code)
	require.Contains(t, out, "proxies.git.prepare")
	code, out = validate("--config", good, "--edge", edgeBad)
	require.Equal(t, 1, code)
	require.Contains(t, out, `proxy "gitlab" is not configured on the control plane`)
	code, out = validate("--config", old)
	require.Equal(t, 1, code)
	require.Contains(t, out, "egress")
	code, out = validate("--edge", edgeOK)
	require.Equal(t, 1, code)
	require.Contains(t, out, "--edge needs --config")

	// orc dev fails on the same before it starts
	var o, e bytes.Buffer
	require.Equal(t, 1, run([]string{"orc", "dev", "--config", good, "--edge", edgeBad}, &o, &e))
	require.Contains(t, e.String(), `proxy "gitlab" is not configured on the control plane`)
}

func TestEdgePluginProxies(t *testing.T) {
	caps, proxies, err := edgePlugins(map[string]any{"github": map[string]any{}}, nil)
	require.NoError(t, err)
	require.Contains(t, caps, "github.ci-logs")
	require.Equal(t, []string{"github-actions"}, proxies)

	_, _, err = edgePlugins(map[string]any{"github": map[string]any{"ci_logs_proxy": "gh"}}, nil)
	require.Error(t, err)

	caps, proxies, err = edgePlugins(map[string]any{"jira": map[string]any{}}, nil)
	require.NoError(t, err)
	require.Contains(t, caps, "jira.read")
	require.Contains(t, caps, "jira.write")
	require.Equal(t, []string{"jira"}, proxies)

	_, _, err = edgePlugins(map[string]any{"nope": map[string]any{}}, nil)
	require.ErrorContains(t, err, `unknown plugin "nope"`)
	_, _, err = edgePlugins(map[string]any{"github": map[string]any{"bogus": 1}}, nil)
	require.Error(t, err)

	cpCfg := cpConfig{Proxies: map[string]proxyConfig{"git": {}}}
	edgeCfg := edgeConfig{ID: "e1", Plugins: map[string]any{"github": map[string]any{}}}
	require.ErrorContains(t, checkEdgeProxies(cpCfg, edgeCfg), `proxy "github-actions" is not configured`)
	cpCfg.Plugins = map[string]any{"github": map[string]any{}}
	require.NoError(t, checkEdgeProxies(cpCfg, edgeCfg), "plugin proxies need no hand-written entry")
}

func TestProxyEntriesPluginProxies(t *testing.T) {
	ints := &integrations{built: map[string]plugin.Contribution{"acme": {Proxies: map[string]cp.Proxy{"acme-api": &cp.ScriptProxy{}}}}}
	got, err := proxyEntries(cpConfig{Proxies: map[string]proxyConfig{"git": {URL: "https://github.com", Prepare: "req.path = req.path;"}}}, ints)
	require.NoError(t, err)
	require.Equal(t, []string{"acme-api", "git"}, sortedKeys(got))

	_, err = proxyEntries(cpConfig{Proxies: map[string]proxyConfig{"acme-api": {URL: "https://x.example", Prepare: "req.path = req.path;"}}}, ints)
	require.ErrorContains(t, err, `proxies.acme-api is also provided by plugin "acme"`)
}
