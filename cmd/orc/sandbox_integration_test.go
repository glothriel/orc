//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/edge"
	"orc/internal/sandbox/host"
	"orc/internal/script"
	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
)

// noEdges is an EdgeHandler for a CP that only serves egress.
type noEdges struct{}

func (noEdges) Connected(context.Context, core.EdgeInfo) error          { return nil }
func (noEdges) Message(context.Context, string, core.EdgeMessage) error { return nil }
func (noEdges) Disconnected(context.Context, string)                    {}

// fakeGitHub serves the bare repositories under root over smart HTTP,
// only with the CP's token.
func fakeGitHub(t *testing.T, root, token string) *url.URL {
	t.Helper()
	backend, err := exec.Command("git", "--exec-path").Output()
	require.NoError(t, err)
	h := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(backend)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true"},
	}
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

func TestSandboxGitThroughCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	remotes := t.TempDir()
	bare := makeRemote(t, remotes, "acme/app", map[string]string{"README.md": "hello from acme\n"})
	makeRemote(t, remotes, "acme/secret", map[string]string{"README.md": "secret\n"})

	gh := fakeGitHub(t, remotes, "gh-token")
	srv := grpctransport.NewServer("127.0.0.1:0", map[string]string{"e1": "edge-token"}, sys.NewClock(), nil)
	srv.HandleEgress(cp.NewEgress(map[string]cp.Upstream{
		"git": cp.GitUpstream{Base: gh, Token: func(context.Context) (string, error) { return "gh-token", nil }, Repos: []string{"acme/app"}, PushBranches: []string{"orc/*"}},
	}, nil, nil))
	addr, err := srv.Listen(ctx)
	require.NoError(t, err)
	go func() { _ = srv.Serve(ctx, noEdges{}) }()
	tunnel := grpctransport.NewEgressClient(addr, "edge-token")
	defer func() { _ = tunnel.Close() }()

	pusher := core.SandboxAccess{Job: "i/n/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "orc/test"}}}
	runAs := func(access core.SandboxAccess, script string) (int, string) {
		var out bytes.Buffer
		code, err := runInSandbox(ctx, host.Driver{Root: t.TempDir()}, tunnel, []edge.Proxy{gitProxy(t)}, access, core.SandboxExec{
			Args:   []string{"bash", "-c", script},
			Env:    map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_TERMINAL_PROMPT": "0"},
			Stdout: &out, Stderr: &out,
		}, slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		return code, out.String()
	}
	run := func(script string) (int, string) { return runAs(pusher, script) }
	commit := `set -e
git clone -q https://github.com/acme/app
cd app
echo change > f
git add f
git -c user.name=t -c user.email=t@t commit -qm change
`

	// clone and push the real GitHub URL; nothing in the sandbox knows a
	// GitHub credential
	code, out := run(`set -e
git clone -q https://github.com/acme/app
cat app/README.md
cd app
git config remote.origin.url
echo change > f
git add f
git -c user.name=t -c user.email=t@t commit -qm change
git push -q origin HEAD:refs/heads/orc/test
env | grep -ci github_token || true`)
	require.Equal(t, 0, code, out)
	require.Contains(t, out, "hello from acme\n")
	require.Contains(t, out, "https://github.com/acme/app\n", "the configured remote stays the real URL (insteadOf applies on use)")
	pushed, err := exec.Command("git", "-C", bare, "log", "-1", "--format=%s", "orc/test").Output()
	require.NoError(t, err)
	require.Equal(t, "change\n", string(pushed))

	// pushes only within the grant and the CP's push branches
	for _, c := range []struct {
		name   string
		access core.SandboxAccess
		ref    string
		want   string
	}{
		{"read-only grant", core.SandboxAccess{Job: "i/n/1"}, "orc/test", "read only"},
		// git shows no body of a refused POST: the CP's reason is in its log
		{"other branch", pusher, "orc/other", ""},
		{"granted, but not a CP push branch", core.SandboxAccess{Push: []core.PushRef{{Repo: "acme/app", Branch: "main"}}}, "main", ""},
	} {
		code, out := runAs(c.access, commit+"git push -q origin HEAD:refs/heads/"+c.ref)
		require.NotEqual(t, 0, code, c.name)
		require.Contains(t, out, "403", c.name)
		require.Contains(t, out, c.want, c.name)
	}
	refs, err := exec.Command("git", "-C", bare, "for-each-ref", "--format=%(refname) %(subject)").Output()
	require.NoError(t, err)
	require.Equal(t, "refs/heads/main init\nrefs/heads/orc/test change\n", string(refs))

	// a repository the CP does not allow
	code, out = run(`git clone -q https://github.com/acme/secret`)
	require.NotEqual(t, 0, code)
	require.Contains(t, out, "403")

	// the gateway without the sandbox's token
	code, out = run(`curl -s -o /dev/null -w '%{http_code}' "$ORC_SERVICE_GIT/acme/app.git/info/refs?service=git-upload-pack"`)
	require.Equal(t, 0, code)
	require.Equal(t, "401", out)
	code, out = run(`curl -s -o /dev/null -w '%{http_code}' -u orc:wrong "$ORC_SERVICE_GIT/acme/app.git/info/refs?service=git-upload-pack"`)
	require.Equal(t, 0, code)
	require.Equal(t, "401", out)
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
    type: check
    cmd: "echo vm > vm.txt && git add vm.txt && git commit -q -m vmcommit"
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
// edge.yaml's git_identity, has author and committer equal to it. The
// sandbox has no global git config of its own set by the test and the edge's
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
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"+
		"plugins: { github: { api_url: \""+gh.String()+"\", token_env: DEV_GH_TOKEN, repos: [org/api], poll_interval: 1h } }\n"+
		"egress: { git: { kind: git, url: \""+gh.String()+"\", push_branches: [bot/*] } }\n"), 0o600))
	require.NoError(t, os.WriteFile(f.edgeYAML, []byte("id: laptop\nroot: edge-root\nrepos: [org/api]\n"+
		"git_identity: { name: Bot Name, email: bot@example.com }\n"+
		"sandbox: { driver: firecracker, proxies: [{ name: git, env: \""+gitProxyEnv+"\" }] }\n"), 0o600))
	code, out, errOut := f.run(t, "--start", "build", "--input", "issue=ABC-1", "--exit")
	require.Contains(t, out, " success ", "code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	require.Equal(t, "vmcommit|Bot Name,bot@example.com,Bot Name,bot@example.com",
		gitRun(t, f.bare, "log", "-1", "--format=%s|%an,%ae,%cn,%ce", "bot/ABC-1"))
}

// gitProxyEnv is the env script of the git proxy: https://github.com/ remotes
// go through the gateway, with the token as basic auth.
const gitProxyEnv = "return { GIT_CONFIG_COUNT: '1', GIT_CONFIG_KEY_0: 'url.http://orc:' + token + '@' + url.replace('http://', '') + '/.insteadOf', GIT_CONFIG_VALUE_0: 'https://github.com/' }"

func gitProxy(t *testing.T) edge.Proxy {
	t.Helper()
	sc, err := script.Compile("git", edge.EnvParams, gitProxyEnv)
	require.NoError(t, err)
	return edge.Proxy{Name: "git", Env: sc}
}
