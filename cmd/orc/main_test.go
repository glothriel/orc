package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/urfave/cli/v2"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"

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
		{"start no args", []string{"start"}, 1, nil, []string{"expected one <workflow> argument"}},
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
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\n"), 0o600))
	var out, errOut bytes.Buffer
	code := run([]string{"orc", "validate", "--config", cfg, "../../internal/dsl/testdata/valid"}, &out, &errOut)
	require.Equal(t, 1, code)
	require.Contains(t, errOut.String(), `unknown type "jira.comment"`, "integrations absent from the config are not registered")
	full := filepath.Join(dir, "full.yaml")
	require.NoError(t, os.WriteFile(full, []byte("workflows_dir: d\ngithub: {token_env: X}\njira: {base_url: x}\n"), 0o600))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"orc", "validate", "--config", full, "../../internal/dsl/testdata/valid"}, &out, &errOut), errOut.String())
	require.Equal(t, 1, run([]string{"orc", "validate", "--config", "missing.yaml", "x"}, &out, &errOut))
}

func TestValidatePluginNodeTypes(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, "w.yaml")
	require.NoError(t, os.WriteFile(wf, []byte("version: 1\nname: w\nnodes:\n  a:\n    type: slack.reply\n    thread: C1:1.2\n    body: hi\n    on: { done: done, failed: done }\n  done: { type: end }\n"), 0o600))
	var out, errOut bytes.Buffer
	code := run([]string{"orc", "validate", wf}, &out, &errOut)
	require.Equal(t, 0, code, errOut.String()+out.String())
	cfg := filepath.Join(dir, "orc.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\n"), 0o600))
	out.Reset()
	errOut.Reset()
	code = run([]string{"orc", "validate", "--config", cfg, wf}, &out, &errOut)
	require.Equal(t, 1, code)
	require.Contains(t, errOut.String(), `unknown type "slack.reply"`)
	require.Contains(t, errOut.String(), `plugin "slack" is not configured`)
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\nplugins:\n  slack: { bot_token_env: X, signing_secret_env: Y }\n"), 0o600))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"orc", "validate", "--config", cfg, wf}, &out, &errOut), errOut.String())
}

func TestIntegrationConfigErrors(t *testing.T) {
	t.Setenv("ORC_TEST_SET", "x")
	t.Setenv("ORC_TEST_EMPTY", "")
	for _, tc := range []struct {
		name string
		cfg  cpConfig
		want string
	}{
		{"github token missing", cpConfig{GitHub: &githubConfig{}}, "github needs a credential"},
		{"github token unset", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_EMPTY"}}, "environment variable ORC_TEST_EMPTY is not set"},
		{"github secret unset", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", WebhookSecretEnv: "ORC_TEST_EMPTY"}}, "github.webhook_secret_env"},
		{"github poll interval", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", PollInterval: "soon"}}, "github.poll_interval"},
		{"github app and token", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", AppIDEnv: "ORC_TEST_SET", PrivateKeyEnv: "ORC_TEST_SET"}}, "mutually exclusive"},
		{"github token and id only", cpConfig{GitHub: &githubConfig{TokenEnv: "ORC_TEST_SET", AppIDEnv: "ORC_TEST_SET"}}, "mutually exclusive"},
		{"github id only", cpConfig{GitHub: &githubConfig{AppIDEnv: "ORC_TEST_SET"}}, "github.app_id_env and github.private_key_env must be set together"},
		{"github key only", cpConfig{GitHub: &githubConfig{PrivateKeyEnv: "ORC_TEST_SET"}}, "must be set together"},
		{"github app without repos", cpConfig{GitHub: &githubConfig{AppIDEnv: "ORC_TEST_SET", PrivateKeyEnv: "ORC_TEST_SET"}}, "github.app_id_env needs github.repos"},
		{"github app id unset", cpConfig{GitHub: &githubConfig{AppIDEnv: "ORC_TEST_EMPTY", PrivateKeyEnv: "ORC_TEST_SET", Repos: []string{"o/r"}}}, "github.app_id_env: environment variable ORC_TEST_EMPTY"},
		{"github app key unset", cpConfig{GitHub: &githubConfig{AppIDEnv: "ORC_TEST_SET", PrivateKeyEnv: "ORC_TEST_EMPTY", Repos: []string{"o/r"}}}, "github.private_key_env: environment variable ORC_TEST_EMPTY"},
		{"github app id not numeric", cpConfig{GitHub: &githubConfig{AppIDEnv: "ORC_TEST_SET", PrivateKeyEnv: "ORC_TEST_SET", Repos: []string{"o/r"}}}, "github.app_id_env (ORC_TEST_SET)"},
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
		{"cp edge without token_env", []string{"cp", "--config", write("a.yaml", "workflows_dir: d\nedges: [{id: e1}]\n")}, "every edge needs id and token_env"},
		{"cp token not set", []string{"cp", "--config", write("b.yaml", "workflows_dir: d\nedges: [{id: e1, token_env: ORC_TEST_EMPTY}]\n")}, "edge e1: environment variable ORC_TEST_EMPTY is not set"},
		{"cp bad listen", []string{"cp", "--config", write("c.yaml", "workflows_dir: d\nlisten: {grpc: \"256.0.0.1:1\"}\nedges: [{id: e1, token_env: ORC_TEST_SET}]\n")}, "grpc listen"},
		{"edge without cp", []string{"edge", "--config", write("d.yaml", "id: e1\n")}, "cp.addr and cp.token_env are required"},
		{"edge bad repo pattern", []string{"edge", "--config", write("f.yaml", "id: e1\nrepos: [\"org/a*\"]\n")}, `repos: repository "org/a*": expected org/name or org/*`},
		{"cp bad repo pattern", []string{"cp", "--config", write("g.yaml", "workflows_dir: d\ngithub: {token_env: ORC_TEST_SET, repos: [\"*/x\"]}\n")}, `github.repos: repository "*/x"`},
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

// TestEdgeConfigAgentCommand: a bare command is looked up on PATH, a
// path is relative to edge.yaml.
func TestEdgeConfigAgentCommand(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ in, want string }{
		{"claude-agent-acp", "claude-agent-acp"},
		{"./bin/agent", filepath.Join(dir, "bin/agent")},
		{"/usr/bin/agent", "/usr/bin/agent"},
	} {
		path := filepath.Join(dir, "edge.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\nagents:\n  claude: { command: "+tc.in+" }\n"), 0o600))
		c, err := loadEdgeConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.want, c.Agents["claude"].Command)
	}
}

// TestDBOSPollInterval: dbos.poll_interval is optional (default 1 s) and
// must be a positive duration.
func TestDBOSPollInterval(t *testing.T) {
	dir := t.TempDir()
	load := func(content string) (cpConfig, error) {
		path := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\n"+content), 0o600))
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

func TestGitHubAppDirRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\ngithub: {app_dir: gh-app, repos: [o/r]}\n"), 0o600))
	_, err := loadCPConfig(path)
	require.ErrorContains(t, err, "app_id_env")
	require.ErrorContains(t, err, "private_key_env")
}

func TestGitHubTrustedConfig(t *testing.T) {
	load := func(yml string) (cpConfig, error) {
		path := filepath.Join(t.TempDir(), "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\n"+yml), 0o600))
		return loadCPConfig(path)
	}
	c, err := load("github: {token_env: X}\n")
	require.NoError(t, err)
	require.Empty(t, c.GitHub.Trusted.Permission, "empty means write")
	require.Empty(t, c.GitHub.Trusted.Logins)
	c, err = load("github: {token_env: X, trusted: {logins: [alice, Bob], permission: maintain}}\n")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "Bob"}, c.GitHub.Trusted.Logins)
	require.Equal(t, "maintain", c.GitHub.Trusted.Permission)
	_, err = load("github: {token_env: X, trusted: {permission: owner}}\n")
	require.ErrorContains(t, err, "github.trusted.permission")
	require.ErrorContains(t, err, `"owner"`)
}

func TestManifestsDirConfig(t *testing.T) {
	dir := t.TempDir()
	load := func(content string) (cpConfig, error) {
		path := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\n"+content), 0o600))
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

// TestExamplesValid: the shipped demo workflows validate.
func TestExamplesValid(t *testing.T) {
	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "validate", "../../examples"}, &out, &errOut), errOut.String())
	require.Contains(t, out.String(), "ok demo ")
	require.Contains(t, out.String(), "ok demo-task ")
}

type fakeRepoFiles struct {
	has map[string]error // repo -> Read result error (nil: file exists)
}

func (f fakeRepoFiles) Repo(context.Context, string) (core.Repository, error) {
	return core.Repository{}, nil
}

func (f fakeRepoFiles) Read(_ context.Context, repo, _, _ string) ([]byte, error) {
	if err, ok := f.has[repo]; ok {
		return []byte("base: main\n"), err
	}
	return nil, core.ErrNotFound
}

func writeManifest(t *testing.T, dir, repo, src string) {
	t.Helper()
	p := filepath.Join(dir, "manifests", repo+".yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(src), 0o600))
}

func TestValidateManifests(t *testing.T) {
	copyValid := func(t *testing.T) string {
		dir := t.TempDir()
		require.NoError(t, os.CopyFS(dir, os.DirFS("../../internal/dsl/testdata/valid")))
		return dir
	}
	t.Run("no directory", func(t *testing.T) {
		var out, errOut bytes.Buffer
		require.Equal(t, 0, run([]string{"orc", "validate", copyValid(t)}, &out, &errOut), errOut.String())
	})
	t.Run("valid", func(t *testing.T) {
		dir := copyValid(t)
		writeManifest(t, dir, "org/api", "base: main\n")
		var out, errOut bytes.Buffer
		require.Equal(t, 0, run([]string{"orc", "validate", dir}, &out, &errOut), errOut.String())
	})
	t.Run("unknown key and bad yaml", func(t *testing.T) {
		dir := copyValid(t)
		writeManifest(t, dir, "org/api", "base: main\nbogus: 1\n")
		writeManifest(t, dir, "org/web", "base: [\n")
		var out, errOut bytes.Buffer
		require.Equal(t, 1, run([]string{"orc", "validate", dir}, &out, &errOut))
		require.Contains(t, errOut.String(), filepath.Join(dir, "manifests", "org", "api.yaml")+":2:")
		require.Contains(t, errOut.String(), filepath.Join(dir, "manifests", "org", "web.yaml")+":")
		require.Contains(t, errOut.String(), "validation failed: 2 problem(s)")
	})
	t.Run("file does not check manifests", func(t *testing.T) {
		dir := copyValid(t)
		writeManifest(t, dir, "org/api", "bogus: 1\n")
		var out, errOut bytes.Buffer
		require.Equal(t, 0, run([]string{"orc", "validate", filepath.Join(dir, "child.yaml")}, &out, &errOut), errOut.String())
	})
	t.Run("custom directory name", func(t *testing.T) {
		dir := copyValid(t)
		cfg := filepath.Join(t.TempDir(), "orc.yaml")
		require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: "+dir+"\nmanifests_dir: repos\njira: {base_url: x}\n"), 0o600))
		p := filepath.Join(dir, "repos", "org")
		require.NoError(t, os.MkdirAll(p, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(p, "api.yaml"), []byte("bogus: 1\n"), 0o600))
		var out, errOut bytes.Buffer
		require.Equal(t, 1, run([]string{"orc", "validate", "--config", cfg, dir}, &out, &errOut))
		require.Contains(t, errOut.String(), filepath.Join("repos", "org", "api.yaml")+":1:")
	})
	t.Run("warnings", func(t *testing.T) {
		dir := copyValid(t)
		writeManifest(t, dir, "org/api", "base: main\n")
		writeManifest(t, dir, "org/web", "base: main\n")
		writeManifest(t, dir, "org/db", "base: main\n")
		files := fakeRepoFiles{has: map[string]error{"org/api": nil, "org/db": errors.New("boom")}}
		var errOut bytes.Buffer
		app := &cli.App{ErrWriter: &errOut}
		ctx := cli.NewContext(app, nil, nil)
		probs := validateManifests(ctx, filepath.Join(dir, "manifests"), func() (nodes.RepoFiles, error) { return files, nil })
		require.Empty(t, probs)
		require.Contains(t, errOut.String(), "warning: org/api has .orc/repo.yaml and a central manifest")
		require.Contains(t, errOut.String(), "warning: org/db: cannot read .orc/repo.yaml: boom")
		require.NotContains(t, errOut.String(), "org/web")
		errOut.Reset()
		validateManifests(ctx, filepath.Join(dir, "manifests"), func() (nodes.RepoFiles, error) { return nil, errors.New("no token") })
		require.Contains(t, errOut.String(), "warning: repository manifests not compared")
	})
}

func TestAPIConfigProxy(t *testing.T) {
	t.Setenv("ORC_TEST_PW", "secret")
	_, err := apiConfig(cpConfig{})
	require.ErrorContains(t, err, "auth.password_env is required")

	var cfg cpConfig
	cfg.Auth.Proxy = &proxyConfig{Emails: []string{"a@x.io"}, Groups: []string{"devs"}}
	ac, err := apiConfig(cfg)
	require.NoError(t, err)
	require.Empty(t, ac.Password)
	require.Equal(t, &cp.ProxyAuth{Emails: []string{"a@x.io"}, Groups: []string{"devs"}}, ac.Proxy)

	cfg.Auth.PasswordEnv = "ORC_TEST_PW"
	ac, err = apiConfig(cfg)
	require.NoError(t, err)
	require.Equal(t, "secret", ac.Password)

	path := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\nauth:\n  proxy: {email_header: X-E, groups_header: X-G, emails: [a@x.io], groups: [g]}\n"), 0o600))
	loaded, err := loadCPConfig(path)
	require.NoError(t, err)
	require.Equal(t, &proxyConfig{EmailHeader: "X-E", GroupsHeader: "X-G", Emails: []string{"a@x.io"}, Groups: []string{"g"}}, loaded.Auth.Proxy)
}

func TestEdgeConfigGitIdentity(t *testing.T) {
	for _, tc := range []struct{ in, name, email string }{
		{"", "orc", "orc@localhost"},
		{"git_identity: {name: n, email: e@x}\n", "n", "e@x"},
	} {
		path := filepath.Join(t.TempDir(), "edge.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\n"+tc.in), 0o600))
		c, err := loadEdgeConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.name, c.GitIdentity.Name)
		require.Equal(t, tc.email, c.GitIdentity.Email)
	}
	for _, in := range []string{"git_identity: {name: n}\n", "git_identity: {email: e@x}\n"} {
		path := filepath.Join(t.TempDir(), "edge.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\n"+in), 0o600))
		_, err := loadEdgeConfig(path)
		require.ErrorContains(t, err, "git_identity")
	}
}
