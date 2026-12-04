package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantOut    []string
		wantErrOut []string
	}{
		{"valid dir", []string{"validate", "../../internal/dsl/testdata/valid"}, 0, []string{"ok parent ", "ok child "}, nil},
		{"valid file", []string{"validate", "../../internal/dsl/testdata/valid/child.yaml"}, 0, []string{"ok child "}, nil},
		{"invalid file", []string{"validate", "../../internal/dsl/testdata/invalid/rule6-cycle.yaml"}, 1, nil,
			[]string{"testdata/invalid/rule6-cycle.yaml:8: cycle without a budget or wait node: a -> b -> a", "validation failed: 1 problem(s)"}},
		{"invalid dir", []string{"validate", "../../internal/dsl/testdata/invalid"}, 1, nil, []string{"rule2-node-ids.yaml:4:"}},
		{"missing path", []string{"validate", "nope"}, 1, nil, []string{"validate: stat nope"}},
		{"no args", []string{"validate"}, 1, nil, []string{"expected one <file|dir> argument"}},
		{"dev without config", []string{"dev", "--config", "missing.yaml"}, 1, nil, []string{"config: open missing.yaml"}},
		{"cp without config", []string{"cp", "--config", "missing.yaml"}, 1, nil, []string{"config: open missing.yaml"}},
		{"edge without config", []string{"edge", "--config", "missing.yaml"}, 1, nil, []string{"config: open missing.yaml"}},
		{"start unreachable", []string{"start", "--url", "http://127.0.0.1:1", "issue"}, 1, nil, []string{"start: Post"}},
		{"start no args", []string{"start"}, 1, nil, []string{"expected one <definition> argument"}},
		{"start bad input", []string{"start", "--input", "nokv", "x"}, 1, nil, []string{"expected k=v"}},
		{"help", []string{"--help"}, 0, []string{"validate"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(append([]string{"orc"}, tt.args...), &out, &errOut)
			require.Equal(t, tt.wantCode, code, errOut.String())
			for _, w := range tt.wantOut {
				require.Contains(t, out.String(), w)
			}
			for _, w := range tt.wantErrOut {
				require.Contains(t, errOut.String(), w)
			}
		})
	}
}

func TestValidateWithConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "orc.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("definitions_dir: d\n"), 0o600))
	var out, errOut bytes.Buffer
	code := run([]string{"orc", "validate", "--config", cfg, "../../internal/dsl/testdata/valid"}, &out, &errOut)
	require.Equal(t, 1, code)
	require.Contains(t, errOut.String(), `unknown type "jira.comment"`, "integrations absent from the config are not registered")
	full := filepath.Join(dir, "full.yaml")
	require.NoError(t, os.WriteFile(full, []byte("definitions_dir: d\ngithub: {token_env: X}\njira: {base_url: x}\n"), 0o600))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"orc", "validate", "--config", full, "../../internal/dsl/testdata/valid"}, &out, &errOut), errOut.String())
	require.Equal(t, 1, run([]string{"orc", "validate", "--config", "missing.yaml", "x"}, &out, &errOut))
}

func TestIntegrationConfigErrors(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	for _, tc := range []struct {
		name string
		cfg  cpConfig
		want string
	}{
		{"github token missing", cpConfig{GitHub: &githubConfig{}}, "github.token_env is required"},
		{"github token unset", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_EMPTY"}}, "environment variable ORC_TEST_EMPTY is not set"},
		{"github secret unset", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", WebhookSecretEnv: "ORC_TEST_EMPTY"}}, "github.webhook_secret_env"},
		{"github poll interval", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", PollInterval: "soon"}}, "github.poll_interval"},
		{"github app and token", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", AppDir: "x"}}, "mutually exclusive"},
		{"github app without repos", cpConfig{GitHub: &githubConfig{AppDir: "x"}}, "github.app_dir needs github.repos"},
		{"github app dir missing", cpConfig{GitHub: &githubConfig{AppDir: t.TempDir(), Repos: []string{"o/r"}}}, "config.json"},
		{"jira url", cpConfig{Jira: &jiraConfig{}}, "jira.base_url is required"},
		{"jira email", cpConfig{Jira: &jiraConfig{BaseURL: "x"}}, "jira.email_env is required"},
		{"jira token", cpConfig{Jira: &jiraConfig{BaseURL: "x", EmailEnv: "ORC_TEST_SET"}}, "jira.token_env is required"},
		{"jira poll interval", cpConfig{Jira: &jiraConfig{BaseURL: "x", EmailEnv: "ORC_TEST_SET", TokenEnv: "ORC_TEST_SET", PollInterval: "-1s"}}, "jira.poll_interval"},
		{"jira hook", cpConfig{Jira: &jiraConfig{BaseURL: "x", EmailEnv: "ORC_TEST_SET", TokenEnv: "ORC_TEST_SET", WebhookTokenEnv: "ORC_TEST_EMPTY"}}, "jira.webhook_token_env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newIntegrations(tc.cfg, nil)
			require.ErrorContains(t, err, tc.want)
		})
	}
	ints, err := newIntegrations(cpConfig{}, nil)
	require.NoError(t, err)
	require.Empty(t, ints.sources.Names())
	require.Nil(t, ints.github)
	require.Nil(t, ints.jira)
}

func TestSplitConfigErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"cp edge without token_env", []string{"cp", "--config", write("a.yaml", "definitions_dir: d\nedges: [{id: e1}]\n")}, "every edge needs id and token_env"},
		{"cp token not set", []string{"cp", "--config", write("b.yaml", "definitions_dir: d\nedges: [{id: e1, token_env: ORC_TEST_EMPTY}]\n")}, "edge e1: environment variable ORC_TEST_EMPTY is not set"},
		{"cp bad listen", []string{"cp", "--config", write("c.yaml", "definitions_dir: d\nlisten: {grpc: \"256.0.0.1:1\"}\nedges: [{id: e1, token_env: ORC_TEST_SET}]\n")}, "grpc listen"},
		{"edge without cp", []string{"edge", "--config", write("d.yaml", "id: e1\n")}, "cp.addr and cp.token_env are required"},
		{"edge bad repo pattern", []string{"edge", "--config", write("f.yaml", "id: e1\nrepos: [\"org/a*\"]\n")}, `repos: repository "org/a*": expected org/name or org/*`},
		{"cp bad repo pattern", []string{"cp", "--config", write("g.yaml", "definitions_dir: d\ngithub: {token_env: ORC_TEST_SET, repos: [\"*/x\"]}\n")}, `github.repos: repository "*/x"`},
		{"edge token not set", []string{"edge", "--config", write("e.yaml", "id: e1\ncp: {addr: \"localhost:1\", token_env: ORC_TEST_EMPTY}\n")}, "environment variable ORC_TEST_EMPTY is not set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			require.Equal(t, 1, run(append([]string{"orc"}, tt.args...), &out, &errOut))
			require.Contains(t, errOut.String(), tt.want)
		})
	}
}

func TestEdgeConfigGitURL(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ in, want string }{
		{"./remotes/{repo}.git", filepath.Join(dir, "remotes/{repo}.git")},
		{"../r/{repo}.git", filepath.Join(filepath.Dir(dir), "r/{repo}.git")},
		{"file:///x/{repo}.git", "file:///x/{repo}.git"},
		{"git@github.com:{repo}.git", "git@github.com:{repo}.git"},
	} {
		path := filepath.Join(dir, "edge.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\ngit_url: \""+tc.in+"\"\n"), 0o600))
		c, err := loadEdgeConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.want, c.GitURL)
	}
}

// TestEdgeConfigRunnerCommand: a bare command is looked up on PATH, a
// path is relative to edge.yaml.
func TestEdgeConfigRunnerCommand(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ in, want string }{
		{"claude-agent-acp", "claude-agent-acp"},
		{"./bin/agent", filepath.Join(dir, "bin/agent")},
		{"/usr/bin/agent", "/usr/bin/agent"},
	} {
		path := filepath.Join(dir, "edge.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\nrunners:\n  claude: { command: "+tc.in+" }\n"), 0o600))
		c, err := loadEdgeConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.want, c.Runners["claude"].Command)
	}
}

// TestDBOSPollInterval: dbos.poll_interval is optional (default 1 s) and
// must be a positive duration.
func TestDBOSPollInterval(t *testing.T) {
	dir := t.TempDir()
	load := func(content string) (cpConfig, error) {
		path := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("definitions_dir: d\n"+content), 0o600))
		return loadCPConfig(path)
	}
	c, err := load("")
	require.NoError(t, err)
	d, err := c.dbosPollInterval()
	require.NoError(t, err)
	require.Equal(t, time.Second, d)
	c, err = load("dbos: {poll_interval: 50ms}\n")
	require.NoError(t, err)
	d, err = c.dbosPollInterval()
	require.NoError(t, err)
	require.Equal(t, 50*time.Millisecond, d)
	for _, bad := range []string{"0s", "-1s", "soon"} {
		_, err = load("dbos: {poll_interval: " + bad + "}\n")
		require.ErrorContains(t, err, "dbos.poll_interval", bad)
	}
}

func TestManifestsDirConfig(t *testing.T) {
	dir := t.TempDir()
	load := func(content string) (cpConfig, error) {
		path := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("definitions_dir: d\n"+content), 0o600))
		return loadCPConfig(path)
	}
	c, err := load("")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "d", "manifests"), c.ManifestsDir)
	c, err = load("manifests_dir: repos/x\n")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "d", "repos", "x"), c.ManifestsDir)
	for _, bad := range []string{"/abs", "../up", "a/../../b", ".."} {
		_, err = load("manifests_dir: " + bad + "\n")
		require.ErrorContains(t, err, "manifests_dir", bad)
	}
}

// TestExamplesValid: the shipped demo definitions validate.
func TestExamplesValid(t *testing.T) {
	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "validate", "../../examples"}, &out, &errOut), errOut.String())
	require.Contains(t, out.String(), "ok demo ")
	require.Contains(t, out.String(), "ok demo-task ")
}
