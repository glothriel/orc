package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/cp"
)

func TestEgressConfig(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	gh := &githubConfig{TokenEnv: "ORC_TEST_SET", Repos: []string{"acme/*"}}
	for _, tc := range []struct {
		name string
		cfg  cpConfig
		want string
	}{
		{"url", cpConfig{Egress: map[string]egressConfig{"a": {URL: "api.example.com", Header: "h", ValueEnv: "ORC_TEST_SET"}}}, "egress.a.url"},
		{"http header", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", ValueEnv: "ORC_TEST_SET"}}}, "kind http needs header and value_env"},
		{"http value unset", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_EMPTY"}}}, "ORC_TEST_EMPTY is not set"},
		{"http repos", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_SET", Repos: []string{"o/r"}}}}, "no repos"},
		{"git without github", cpConfig{Egress: map[string]egressConfig{"g": {Kind: "git"}}}, "needs the github section"},
		{"git credentials", cpConfig{GitHub: gh, Egress: map[string]egressConfig{"g": {Kind: "git", ValueEnv: "ORC_TEST_SET"}}}, "github section"},
		{"http push branches", cpConfig{Egress: map[string]egressConfig{"a": {URL: "https://x", Header: "h", ValueEnv: "ORC_TEST_SET", PushBranches: []string{"bot/*"}}}}, "push_branches"},
		{"git push branches", cpConfig{GitHub: gh, Egress: map[string]egressConfig{"g": {Kind: "git", PushBranches: []string{"*"}}}}, "egress.g.push_branches"},
		{"git repos", cpConfig{GitHub: gh, Egress: map[string]egressConfig{"g": {Kind: "git", Repos: []string{"bad"}}}}, "egress.g.repos"},
		{"actions without github", cpConfig{Egress: map[string]egressConfig{"g": {Kind: "github-actions"}}}, "kind github-actions needs the github section"},
		{"actions push branches", cpConfig{GitHub: gh, Egress: map[string]egressConfig{"g": {Kind: "github-actions", PushBranches: []string{"bot/*"}}}}, "no push_branches"},
		{"actions repos", cpConfig{GitHub: gh, Egress: map[string]egressConfig{"g": {Kind: "github-actions", Repos: []string{"bad"}}}}, "egress.g.repos"},
		{"kind", cpConfig{Egress: map[string]egressConfig{"a": {Kind: "ftp", URL: "https://x"}}}, `"ftp" is not http, git or github-actions`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ints, err := newIntegrations(tc.cfg, nil)
			require.NoError(t, err)
			_, err = egressUpstreams(tc.cfg, ints)
			require.ErrorContains(t, err, tc.want)
		})
	}

	cfg := cpConfig{GitHub: gh, Egress: map[string]egressConfig{
		"anthropic": {URL: "https://api.anthropic.com", Header: "x-api-key", ValueEnv: "ORC_TEST_SET"},
		"git":       {Kind: "git", PushBranches: []string{"bot/*"}},
		"actions":   {Kind: "github-actions"},
	}}
	ints, err := newIntegrations(cfg, nil)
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
	cfg := cpConfig{GitHub: &githubConfig{Repos: []string{"acme/*"}}, Egress: map[string]egressConfig{
		"git":   {Kind: "git", PushBranches: []string{"orc/*"}},
		"other": {Kind: "git", Repos: []string{"x/y"}, PushBranches: []string{"bot"}},
		"api":   {URL: "https://x", Header: "h", ValueEnv: "V"},
	}}
	allowed := pushGuard(cfg)
	require.True(t, allowed("acme/app", "orc/x"), "repos default to github.repos")
	require.True(t, allowed("x/y", "bot"), "any entry allows")
	require.False(t, allowed("acme/app", "bot"), "bot is the other entry's, for x/y only")
	require.False(t, allowed("acme/app", "main"))
	require.False(t, allowed("x/y", "orc/x"))
	require.False(t, allowed("z/z", "orc/x"))
	require.False(t, pushGuard(cpConfig{GitHub: cfg.GitHub})("acme/app", "orc/x"), "no git entry")
}
