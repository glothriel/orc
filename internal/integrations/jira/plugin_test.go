package jira_test

import (
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/integrations/jira"
	"orc/internal/plugin"
)

// yamlDecoder strictly decodes a YAML document, like cmd/orc.
type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func TestPluginContract(t *testing.T) {
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	e := newEnv(t)
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock},
		yamlDecoder("{base_url: "+e.fj.Server().URL+", email_env: JIRA_EMAIL, token_env: JIRA_TOKEN, projects: {ABC: [org/api, org/web]}}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, jira.Plugin(), built)
	require.Contains(t, built.NodeTypes, "jira.comment")
	require.Equal(t, 120*time.Second, built.PollInterval)
	require.True(t, jira.Plugin().Offline().HasProjects)

	repos, ok := built.Projects.Repos("ABC")
	require.True(t, ok)
	require.Equal(t, []string{"org/api", "org/web"}, repos)
	_, ok = built.Projects.Repos("NOPE")
	require.False(t, ok)
	project, ok := built.Projects.Project("jira:ABC-12")
	require.True(t, ok)
	require.Equal(t, "ABC", project)
	_, ok = built.Projects.Project("github:org/api#1")
	require.False(t, ok)
}

func TestPluginConfigErrors(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	for _, tc := range []struct{ name, cfg, want string }{
		{"url", "{}", "plugins.jira.base_url is required"},
		{"email", "{base_url: x}", "plugins.jira.email_env is required"},
		{"token", "{base_url: x, email_env: ORC_TEST_SET}", "plugins.jira.token_env is required"},
		{"email unset", "{base_url: x, email_env: ORC_TEST_EMPTY, token_env: ORC_TEST_SET}", "environment variable ORC_TEST_EMPTY is not set"},
		{"poll interval", "{base_url: x, email_env: ORC_TEST_SET, token_env: ORC_TEST_SET, poll_interval: -1s}", "plugins.jira.poll_interval"},
		{"hook", "{base_url: x, email_env: ORC_TEST_SET, token_env: ORC_TEST_SET, webhook_token_env: ORC_TEST_EMPTY}", "plugins.jira.webhook_token_env"},
		{"bad repo", `{base_url: x, email_env: ORC_TEST_SET, token_env: ORC_TEST_SET, projects: {ABC: ["*/x"]}}`, `plugins.jira.projects.ABC: repository "*/x"`},
		{"projects shape", "{base_url: x, email_env: ORC_TEST_SET, token_env: ORC_TEST_SET, projects: {ABC: org/api}}", "projects"},
		{"unknown key", "{base_url: x, nope: 1}", "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := jira.Plugin().Build(plugin.PluginDeps{}, yamlDecoder(tc.cfg))
			require.ErrorContains(t, err, tc.want)
		})
	}
}
