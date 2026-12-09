//go:build integration

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// devFixture is a workflows dir, configs and one remote repository.
type devFixture struct {
	dir, orcYAML, edgeYAML, remotes, bare string
}

func newDevFixture(t *testing.T, defs map[string]string, edgeExtra string) devFixture {
	t.Helper()
	dir := t.TempDir()
	f := devFixture{dir: dir, remotes: filepath.Join(dir, "remotes")}
	f.bare = makeRemote(t, f.remotes, "org/api", map[string]string{
		".orc/repo.yaml": "description: API\nbase: main\nvalidate: [test -f hello.txt]\nsetup: [touch .setup-done]\n",
		"README.md":      "api\n",
	})
	writeFiles(t, filepath.Join(dir, "defs"), defs)
	f.orcYAML = filepath.Join(dir, "orc.yaml")
	f.edgeYAML = filepath.Join(dir, "edge.yaml")
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"), 0o600))
	require.NoError(t, os.WriteFile(f.edgeYAML, []byte("id: laptop\nroot: edge-root\nmax_jobs: 2\ngit_url: \"file://"+f.remotes+"/{repo}.git\"\nrepos: [org/api]\n"+edgeExtra), 0o600))
	return f
}

func (f devFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"orc", "dev", "--config", f.orcYAML, "--edge", f.edgeYAML}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

const gitOnlyWorkflow = `version: 1
name: build
workspace: { repo: org/api, branch: "bot/{{input.issue}}", from: main }
defaults: { on: { failed: bad } }
output: { sha: "{{nodes.push.sha}}" }
nodes:
  sync:
    type: git.sync-base
    on: { up-to-date: write, merged: write, conflict: bad }
  write:
    type: check
    cmd: "echo hello > hello.txt"
    on: { pass: verify, fail: bad }
  verify:
    type: check
    run: validate
    timeout: 1m
    on: { pass: push, fail: bad }
  push:
    type: git.push
    message: "add hello for {{input.issue}}"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestDevGitOnlyWorkflow: a workflow with only
// check and git.* nodes passes in orc dev on local repositories.
func TestDevGitOnlyWorkflow(t *testing.T) {
	f := newDevFixture(t, map[string]string{"build.yaml": gitOnlyWorkflow}, "")
	code, out, errOut := f.run(t, "--start", "build", "--input", "issue=ABC-1", "--exit", "--debug")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	require.Contains(t, out, " success ")
	sha := gitRun(t, f.bare, "rev-parse", "bot/ABC-1")
	require.Contains(t, out, sha)
	require.Equal(t, "add hello for ABC-1", gitRun(t, f.bare, "log", "-1", "--format=%s", "bot/ABC-1"))
	require.Equal(t, "hello", gitRun(t, f.bare, "show", "bot/ABC-1:hello.txt"))
	require.DirExists(t, filepath.Join(f.dir, "edge-root", "sandboxes"), "the workflow run's workspace was in its sandbox")
}

// TestDevGitThroughEgress: the workspace lives in the workflow run's sandbox
// and reaches the repository only through the sandbox's git proxy: the
// clone, fetches and the push go through the CP's proxy (its prepare script
// sets the github token) to GitHub; the push only to the branches the script
// allows.
func TestDevGitThroughEgress(t *testing.T) {
	for _, tc := range []struct {
		name, pushBranch, want string
	}{
		{"push branch", "bot/", " success "},
		{"not a push branch", "release/", " failed "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DEV_GH_TOKEN", "gh-token")
			f := newDevFixture(t, map[string]string{"build.yaml": gitOnlyWorkflow}, "")
			gh := fakeGitHub(t, f.remotes, "gh-token")
			require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"+
				"plugins: { github: { api_url: \""+gh.String()+"\", token: env:DEV_GH_TOKEN, repos: [org/api], poll_interval: 1h } }\n"+
				"proxies: { git: { url: \""+gh.String()+"\", prepare: "+gitPrepareYAML(t, []string{"org/api"}, []string{tc.pushBranch})+" } }\n"), 0o600))
			// no git_url: https://github.com/{repo}.git, through the sandbox's git gateway
			require.NoError(t, os.WriteFile(f.edgeYAML, []byte("id: laptop\nroot: edge-root\nrepos: [org/api]\nsandbox: { proxies: [{ name: git, env: \""+gitProxyEnv+"\" }] }\n"), 0o600))
			code, out, errOut := f.run(t, "--start", "build", "--input", "issue=ABC-1", "--exit")
			require.Contains(t, out, tc.want, "code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
			if tc.want == " success " {
				require.Equal(t, "hello", gitRun(t, f.bare, "show", "bot/ABC-1:hello.txt"))
				return
			}
			require.Empty(t, gitRun(t, f.bare, "branch", "--list", "bot/*"), "nothing pushed")
		})
	}
}
