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
	dir, orcYAML, workerYAML, remotes, bare string
}

func newDevFixture(t *testing.T, defs map[string]string, workerExtra string) devFixture {
	t.Helper()
	dir := t.TempDir()
	f := devFixture{dir: dir, remotes: filepath.Join(dir, "remotes")}
	f.bare = makeRemote(t, f.remotes, "org/api", map[string]string{
		".orc/repo.yaml": "description: API\nbase: main\nvalidate: [test -f hello.txt]\nsetup: [touch .setup-done]\n",
		"README.md":      "api\n",
	})
	writeFiles(t, filepath.Join(dir, "defs"), defs)
	f.orcYAML = filepath.Join(dir, "orc.yaml")
	f.workerYAML = filepath.Join(dir, "worker.yaml")
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"), 0o600))
	require.NoError(t, os.WriteFile(f.workerYAML, []byte("id: laptop\nroot: worker-root\nconcurrency_pools: {heavy: 2}\ngit_url: \"file://"+f.remotes+"/{repo}.git\"\nrepos: [org/api]\n"+workerExtra), 0o600))
	return f
}

func (f devFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"orc", "dev", "--config", f.orcYAML, "--worker", f.workerYAML}, args...), &out, &errOut)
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
    type: shell
    cmd: "echo hello > hello.txt"
    on: { pass: verify, fail: bad }
  verify:
    type: shell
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
	require.DirExists(t, filepath.Join(f.dir, "worker-root", "sandboxes"), "the workflow run's workspace was in its sandbox")
}
