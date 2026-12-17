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
	"orc/internal/secret"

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
		{"worker without config", []string{"worker", "--config", "missing.yaml"}, 1, nil, []string{"config: open missing.yaml"}},
		{"start unreachable", []string{"start", "--url", "http://127.0.0.1:1", "issue"}, 1, nil, []string{"start: Post"}},
		{"start no args", []string{"start"}, 1, nil, []string{"expected one <workflow> argument"}},
		{"start bad input", []string{"start", "--input", "nokv", "x"}, 1, nil, []string{"expected k=v"}},
		{"help", []string{"--help"}, 0, []string{"validate"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ORC_UI_PASSWORD", "pw")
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
	require.NoError(t, os.WriteFile(full, []byte("workflows_dir: d\nplugins:\n  github: {token: env:X, repos: [o/r]}\n  jira: {base_url: https://j.example, email: env:E, token: env:T}\nproxies:\n  oci-hub: { url: 'https://o.example', prepare: 'req.path = req.path;' }\n  anthropic: { url: 'https://a.example', prepare: 'req.path = req.path;' }\n"), 0o600))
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
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\nplugins:\n  slack: { bot_token: \"env:X\", signing_secret: \"env:Y\" }\n"), 0o600))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, run([]string{"orc", "validate", "--config", cfg, wf}, &out, &errOut), errOut.String())
}

func TestIntegrationConfigErrors(t *testing.T) {
	ints, err := newIntegrations(cpConfig{}, nil, nil)
	require.NoError(t, err)
	require.Empty(t, ints.sources.Names())
}

func TestTopLevelJiraIsAnError(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\njira: {base_url: https://j.example, email: env:E, token: env:T}\n"), 0o600))
	_, err := loadCPConfig(cfg)
	require.ErrorContains(t, err, "jira")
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
		{"cp worker without token", []string{"cp", "--config", write("a.yaml", "workflows_dir: d\nworkers: [{id: e1}]\n")}, "every worker needs id and token"},
		{"cp token_env", []string{"cp", "--config", write("b.yaml", "workflows_dir: d\nworkers: [{id: e1, token_env: X}]\n")}, "token_env"},
		{"cp token bare name", []string{"cp", "--config", write("b2.yaml", "workflows_dir: d\nworkers: [{id: e1, token: ORC_TEST_SET}]\n")}, "workers e1: token"},
		{"cp token unconfigured store", []string{"cp", "--config", write("b3.yaml", "workflows_dir: d\nworkers: [{id: e1, token: \"op:x\"}]\n")}, "workers e1: token"},
		{"worker bwserve token", []string{"worker", "--config", write("b4.yaml", "id: e1\ncp: {addr: \"localhost:1\", token: \"bwserve:x\"}\n")}, "the worker has no stores"},
		{"cp bad listen", []string{"cp", "--config", write("c.yaml", "workflows_dir: d\nlisten: {grpc: \"256.0.0.1:1\"}\nworkers: [{id: e1, token: \"env:ORC_TEST_SET\"}]\n")}, "grpc listen"},
		{"worker without cp", []string{"worker", "--config", write("d.yaml", "id: e1\n")}, "cp.addr and cp.token are required"},
		{"worker bad repo pattern", []string{"worker", "--config", write("f.yaml", "id: e1\nrepos: [\"org/a*\"]\n")}, `repos: repository "org/a*": expected org/name or org/*`},
		{"cp bad repo pattern", []string{"cp", "--config", write("g.yaml", "workflows_dir: d\nplugins:\n  github: {token: env:ORC_TEST_SET, repos: [\"*/x\"]}\n")}, `plugins.github.repos: repository "*/x"`},
		{"cp top-level github", []string{"cp", "--config", write("h.yaml", "workflows_dir: d\ngithub: {token: env:ORC_TEST_SET}\n")}, "github"},
		{"worker token not set", []string{"worker", "--config", write("e.yaml", "id: e1\ncp: {addr: \"localhost:1\", token: \"env:ORC_TEST_EMPTY\"}\n")}, "environment variable ORC_TEST_EMPTY is not set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			require.Equal(t, 1, run(append([]string{"orc"}, tt.args...), &out, &errOut))
			require.Contains(t, errOut.String(), tt.want)
		})
	}
}

func TestWorkerConfigGitURL(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ in, want string }{
		{"./remotes/{repo}.git", filepath.Join(dir, "remotes/{repo}.git")},
		{"../r/{repo}.git", filepath.Join(filepath.Dir(dir), "r/{repo}.git")},
		{"file:///x/{repo}.git", "file:///x/{repo}.git"},
		{"git@github.com:{repo}.git", "git@github.com:{repo}.git"},
	} {
		path := filepath.Join(dir, "worker.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\ngit_url: \""+tc.in+"\"\n"), 0o600))
		c, err := loadWorkerConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.want, c.GitURL)
	}
}

// TestWorkerConfigAgentCommand: a bare command is looked up on PATH, a
// path is relative to worker.yaml.
func TestWorkerConfigAgentCommand(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ in, want string }{
		{"claude-agent-acp", "claude-agent-acp"},
		{"./bin/agent", filepath.Join(dir, "bin/agent")},
		{"/usr/bin/agent", "/usr/bin/agent"},
	} {
		path := filepath.Join(dir, "worker.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\nagents:\n  claude: { command: "+tc.in+" }\n"), 0o600))
		c, err := loadWorkerConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.want, c.Agents["claude"].Command)
	}
}

// TestWorkerConfigDefaultAgent: default: true wins, else the first agent in
// the order of the file.
func TestWorkerConfigDefaultAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.yaml")
	for _, tc := range []struct{ agents, want, err string }{
		{"", "", ""},
		{"agents:\n  zed: { command: z }\n  codex: { command: c }\n  amp: { command: a }\n", "zed", ""},
		{"agents: { zed: { command: z }, amp: { command: a, default: false } }\n", "zed", ""},
		{"agents:\n  zed: { command: z }\n  amp: { command: a, default: true }\n", "amp", ""},
		{"agents:\n  zed: { command: z, default: true }\n  amp: { command: a, default: true }\n", "", "default: true on more than one agent: amp, zed"},
	} {
		require.NoError(t, os.WriteFile(path, []byte("id: e\n"+tc.agents), 0o600))
		c, err := loadWorkerConfig(path)
		if tc.err != "" {
			require.ErrorContains(t, err, tc.err)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, tc.want, c.defaultAgent)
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
		require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: "+dir+"\nmanifests_dir: repos\nplugins:\n  jira: {base_url: https://j.example, email: env:E, token: env:T}\n"), 0o600))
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
	res := secret.NewResolver(nil)
	_, err := apiConfig(cpConfig{}, res)
	require.ErrorContains(t, err, "auth.password is required")

	var cfg cpConfig
	cfg.Auth.Proxy = &authProxyConfig{Emails: []string{"a@x.io"}, Groups: []string{"devs"}}
	ac, err := apiConfig(cfg, res)
	require.NoError(t, err)
	require.Nil(t, ac.PasswordFunc)
	require.Equal(t, &cp.ProxyAuth{Emails: []string{"a@x.io"}, Groups: []string{"devs"}}, ac.Proxy)

	cfg.Auth.Password = "env:ORC_TEST_PW"
	ac, err = apiConfig(cfg, res)
	require.NoError(t, err)
	got, err := ac.PasswordFunc(context.Background())
	require.NoError(t, err)
	require.Equal(t, "secret", got)
	t.Setenv("ORC_TEST_PW", "rotated")
	got, err = ac.PasswordFunc(context.Background())
	require.NoError(t, err)
	require.Equal(t, "rotated", got)

	path := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\nauth:\n  proxy: {email_header: X-E, groups_header: X-G, emails: [a@x.io], groups: [g]}\n"), 0o600))
	loaded, err := loadCPConfig(path)
	require.NoError(t, err)
	require.Equal(t, &authProxyConfig{EmailHeader: "X-E", GroupsHeader: "X-G", Emails: []string{"a@x.io"}, Groups: []string{"g"}}, loaded.Auth.Proxy)
}

func TestWorkerConfigGitIdentity(t *testing.T) {
	for _, tc := range []struct{ in, name, email string }{
		{"", "orc", "orc@localhost"},
		{"git_identity: {name: n, email: e@x}\n", "n", "e@x"},
	} {
		path := filepath.Join(t.TempDir(), "worker.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\n"+tc.in), 0o600))
		c, err := loadWorkerConfig(path)
		require.NoError(t, err)
		require.Equal(t, tc.name, c.GitIdentity.Name)
		require.Equal(t, tc.email, c.GitIdentity.Email)
	}
	for _, in := range []string{"git_identity: {name: n}\n", "git_identity: {email: e@x}\n"} {
		path := filepath.Join(t.TempDir(), "worker.yaml")
		require.NoError(t, os.WriteFile(path, []byte("id: e\n"+in), 0o600))
		_, err := loadWorkerConfig(path)
		require.ErrorContains(t, err, "git_identity")
	}
}

func TestUnknownTypeHintRemovedType(t *testing.T) {
	hint := unknownTypeHint(newPluginRegistry(nil), nil)
	require.Contains(t, hint("repos.catalog"), "removed")
	require.Contains(t, hint("repos.catalog"), "docs/migrations/v0.20.0.md")
	require.Empty(t, hint("repos.other"))
}

func TestConfigChecksRefs(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) error {
		path := filepath.Join(dir, "orc.yaml")
		require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\n"+body), 0o600))
		_, err := loadCPConfig(path)
		return err
	}
	require.NoError(t, load("auth: { password: \"env:PW\" }\n"))
	require.ErrorContains(t, load("auth: { password: PW }\n"), "auth.password")
	require.ErrorContains(t, load("auth: { password: \"vault:x\" }\n"), "unknown store")
	require.ErrorContains(t, load("auth: { password: \"op:v/i/f\" }\n"), opRefError)
	require.NoError(t, load("auth: { password: \"bwserve:id\" }\nplugins: { bwserve: { url: \"http://127.0.0.1:8087\" } }\n"))
	opConfigured := load("auth: { password: \"op:v/i/f\" }\nplugins: { op: {token: \"env:OPT\"} }\n")
	if opBuilt {
		require.NoError(t, opConfigured)
	} else {
		require.ErrorContains(t, opConfigured, "-tags op")
	}
	require.Error(t, load("auth: { password_env: PW }\n"))
}

func TestOldProcessCommandIsUnknown(t *testing.T) {
	var out, errOut bytes.Buffer
	require.Equal(t, 1, run([]string{"orc", "edge", "--config", "x.yaml"}, &out, &errOut))
	require.NotContains(t, errOut.String(), "worker")
}

func TestOldProcessFlagIsUnknown(t *testing.T) {
	for _, cmd := range []string{"dev", "validate"} {
		t.Run(cmd, func(t *testing.T) {
			var out, errOut bytes.Buffer
			require.Equal(t, 1, run([]string{"orc", cmd, "--edge", "x.yaml"}, &out, &errOut))
			require.Contains(t, errOut.String(), "flag provided but not defined")
			require.NotContains(t, errOut.String(), "worker")
		})
	}
}

func TestOldProcessConfigKeyIsUnknown(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("workflows_dir: d\nedges: [{id: e1, token: \"env:X\"}]\n"), 0o600))
	_, err := loadCPConfig(cfg)
	require.ErrorContains(t, err, `unknown field "edges"`)
	require.NotContains(t, err.Error(), "workers")
}
