package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/cp"
	"orc/internal/plugin"
)

func TestEgressConfig(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	gh := map[string]any{"github": map[string]any{"token_env": "ORC_TEST_SET", "repos": []string{"acme/*"}}}
	for _, tc := range []struct {
		name string
		cfg  cpConfig
		want string
	}{
		{"url", cpConfig{Egress: map[string]egressConfig{"a": {URL: "api.example.com", Header: "h", ValueEnv: "ORC_TEST_SET"}}}, "egress.a.url"},
		{"http header", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", ValueEnv: "ORC_TEST_SET"}}}, "kind http needs header and value_env"},
		{"http value unset", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_EMPTY"}}}, "ORC_TEST_EMPTY is not set"},
		{"http repos", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_SET", Repos: []string{"o/r"}}}}, "no repos"},
		{"git without git host", cpConfig{Egress: map[string]egressConfig{"g": {Kind: "git"}}}, "needs a plugin with a git host"},
		{"git unknown git host", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "git", GitHost: "gitlab"}}}, `git_host: "gitlab" is not a plugin with a git host (git hosts: github)`},
		{"git without repos", cpConfig{Plugins: map[string]any{"github": map[string]any{"token_env": "ORC_TEST_SET"}}, Egress: map[string]egressConfig{"g": {Kind: "git"}}}, "no repositories"},
		{"git credentials", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "git", ValueEnv: "ORC_TEST_SET"}}}, "git host"},
		{"http push branches", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_SET", PushBranches: []string{"bot/*"}}}}, "push_branches"},
		{"git push branches", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "git", PushBranches: []string{"*"}}}}, "egress.g.push_branches"},
		{"git repos", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "git", Repos: []string{"bad"}}}}, "egress.g.repos"},
		{"actions without github", cpConfig{Egress: map[string]egressConfig{"g": {Kind: "github:actions"}}}, `"github:actions" is not http or git`},
		{"old actions kind", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "github-actions"}}}, `"github-actions" is not http, git or github:actions`},
		{"actions push branches", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "github:actions", PushBranches: []string{"bot/*"}}}}, "push_branches"},
		{"actions repos", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"g": {Kind: "github:actions", Repos: []string{"bad"}}}}, "egress.g: kind github:actions: repos"},
		{"kind", cpConfig{Plugins: gh, Egress: map[string]egressConfig{"a": {Kind: "ftp", URL: "https://x"}}}, `"ftp" is not http, git or github:actions`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ints, err := newIntegrations(tc.cfg, nil, nil)
			require.NoError(t, err)
			_, err = egressUpstreams(tc.cfg, ints)
			require.ErrorContains(t, err, tc.want)
		})
	}

	cfg := cpConfig{Plugins: gh, Egress: map[string]egressConfig{
		"anthropic": {URL: "https://api.anthropic.com", Header: "x-api-key", ValueEnv: "ORC_TEST_SET"},
		"git":       {Kind: "git", PushBranches: []string{"bot/*"}},
		"actions":   {Kind: "github:actions"},
	}}
	ints, err := newIntegrations(cfg, nil, nil)
	require.NoError(t, err)
	ups, err := egressUpstreams(cfg, ints)
	require.NoError(t, err)
	require.IsType(t, cp.HTTPUpstream{}, ups["anthropic"])
	git, ok := ups["git"].(cp.GitUpstream)
	require.True(t, ok)
	require.Equal(t, "https://github.com", git.Base.String())
	require.Equal(t, []string{"acme/*"}, git.Repos)
	require.Equal(t, []string{"bot/*"}, git.PushBranches)

	actions, ok := ups["actions"].(cp.ActionsUpstream)
	require.True(t, ok)
	require.Equal(t, "https://api.github.com", actions.Base.String())
	require.Equal(t, []string{"acme/*"}, actions.Repos)

	ups, err = egressUpstreams(cpConfig{}, ints)
	require.NoError(t, err)
	require.Nil(t, ups)
}

func TestPushGuard(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	cfg := cpConfig{Plugins: map[string]any{"github": map[string]any{"token_env": "ORC_TEST_SET", "repos": []string{"acme/*"}}}, Egress: map[string]egressConfig{
		"git":   {Kind: "git", PushBranches: []string{"orc/*"}},
		"other": {Kind: "git", Repos: []string{"x/y"}, PushBranches: []string{"bot"}},
		"api":   {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_SET"},
	}}
	ints, err := newIntegrations(cfg, nil, nil)
	require.NoError(t, err)
	require.False(t, ints.pushGuard("acme/app", "orc/x"), "no resolved git entry before the egress is built")
	_, err = egressUpstreams(cfg, ints)
	require.NoError(t, err)
	allowed := ints.pushGuard
	require.True(t, allowed("acme/app", "orc/x"), "repos default to the repos of the git host")
	require.True(t, allowed("x/y", "bot"), "any entry allows")
	require.False(t, allowed("acme/app", "bot"), "bot is the other entry's, for x/y only")
	require.False(t, allowed("acme/app", "main"))
	require.False(t, allowed("x/y", "orc/x"))
	require.False(t, allowed("z/z", "orc/x"))
}

func TestSelectGitHost(t *testing.T) {
	host := func(url string) plugin.Contribution {
		return plugin.Contribution{GitHost: &plugin.GitHost{CloneURL: url}}
	}
	built := map[string]plugin.Contribution{"a": host("https://a"), "b": host("https://b"), "c": {}}
	_, err := selectGitHost(built, "")
	require.ErrorContains(t, err, "several plugins have a git host: set git_host to one of a, b")
	h, err := selectGitHost(built, "b")
	require.NoError(t, err)
	require.Equal(t, "https://b", h.CloneURL)
	_, err = selectGitHost(built, "c")
	require.ErrorContains(t, err, "git hosts: a, b")
	h, err = selectGitHost(map[string]plugin.Contribution{"a": host("https://a"), "c": {}}, "")
	require.NoError(t, err)
	require.Equal(t, "https://a", h.CloneURL)
}
