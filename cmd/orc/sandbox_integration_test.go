//go:build integration

package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/github"
)

// gitBackend serves the bare repositories under root over smart HTTP.
func gitBackend(t *testing.T, root string) http.Handler {
	t.Helper()
	backend, err := exec.Command("git", "--exec-path").Output()
	require.NoError(t, err)
	h := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(backend)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true"},
	}
	// net/http/cgi answers 400 to a chunked body: buffer it, so a large push works
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength < 0 && r.Body != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		h.ServeHTTP(w, r)
	})
}

// fakeGitHub serves the bare repositories under root over smart HTTP,
// only with the CP's token.
func fakeGitHub(t *testing.T, root, token string) *url.URL {
	t.Helper()
	h := gitBackend(t, root)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="github"`)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u
}

const vmCommitWorkflow = `version: 1
name: build
workspace: { repo: org/api, branch: "bot/{{input.issue}}", from: main }
defaults: { on: { failed: bad } }
output: { sha: "{{nodes.push.sha}}" }
nodes:
  sync:
    type: git.sync-base
    on: { up-to-date: commit, merged: commit, conflict: bad }
  commit:
    type: shell
    cmd: "echo vm > vm.txt && git add -A && git commit -q -m vmcommit"
    on: { pass: push, fail: bad }
  push:
    type: git.push
    message: "unused"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestFirecrackerCommitIdentity: a commit made by a command inside a
// firecracker sandbox, in the worktree the workspace prepared there from
// worker.yaml's git_identity, has author and committer equal to it. The
// sandbox has no global git config of its own set by the test and the worker's
// GIT_* variables are not passed. Needs /dev/kvm, docker and the local
// artifacts of a dev build (sandbox-rootfs, sandbox-boot, orc-sandbox-runner),
// signalled like the VM tests by ORC_FC_ROOTFS and ORC_FC_BOOT.
func TestFirecrackerCommitIdentity(t *testing.T) {
	if os.Getenv("ORC_FC_ROOTFS") == "" || os.Getenv("ORC_FC_BOOT") == "" {
		t.Skip("ORC_FC_ROOTFS and ORC_FC_BOOT (artifact directories) are not set")
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		require.NoError(t, os.Unsetenv(k))
	}
	t.Setenv("DEV_GH_TOKEN", "gh-token")
	f := newDevFixture(t, map[string]string{"build.yaml": vmCommitWorkflow}, "")
	gh := fakeGitHub(t, f.remotes, "gh-token")
	t.Cleanup(github.SetGitUpstream(gh.String()))
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"+
		"plugins: { github: { api_url: \""+gh.String()+"\", token: env:DEV_GH_TOKEN, repos: [org/api], poll_interval: 1h } }\n"+
		""), 0o600))
	require.NoError(t, os.WriteFile(f.workerYAML, []byte("id: laptop\nroot: worker-root\nrepos: [org/api]\n"+
		"git_identity: { name: Bot Name, email: bot@example.com }\n"+
		"sandbox: { driver: firecracker }\n"), 0o600))
	code, out, errOut := f.run(t, "--start", "build", "--input", "issue=ABC-1", "--exit")
	require.Contains(t, out, " success ", "code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	require.Equal(t, "vmcommit|Bot Name,bot@example.com,Bot Name,bot@example.com",
		gitRun(t, f.bare, "log", "-1", "--format=%s|%an,%ae,%cn,%ce", "bot/ABC-1"))
}
