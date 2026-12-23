//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"orc/internal/sandbox/host"
	"orc/internal/script"
	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
	"orc/internal/worker"
)

// noWorkers is an WorkerHandler for a CP that only serves access.
type noWorkers struct{}

func (noWorkers) Connected(context.Context, core.WorkerInfo) error          { return nil }
func (noWorkers) Message(context.Context, string, core.WorkerMessage) error { return nil }
func (noWorkers) Disconnected(context.Context, string)                      {}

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
	srv := grpctransport.NewServer("127.0.0.1:0", []string{"e1"}, func(context.Context, string) (string, error) { return "worker-token", nil }, sys.NewClock(), nil)
	gitScript, err := script.Compile("git", cp.ScriptParams, gitPrepare([]string{"acme/app"}, []string{"orc/"}))
	require.NoError(t, err)
	srv.HandleEgress(cp.NewEgress(map[string]cp.Proxy{
		"git": &cp.ScriptProxy{Name: "git", Base: gh, Script: gitScript,
			Funcs: map[string]cp.ScriptFunc{"github.token": func(context.Context, []any) (any, error) { return "gh-token", nil }}},
	}, nil, nil))
	addr, err := srv.Listen(ctx)
	require.NoError(t, err)
	go func() { _ = srv.Serve(ctx, noWorkers{}) }()
	tunnel := grpctransport.NewEgressClient(addr, "worker-token")
	defer func() { _ = tunnel.Close() }()

	pusher := withGateways(core.JobGrant{Job: "i/n/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "orc/test"}}}, "git")
	runAs := func(access core.JobGrant, script string) (int, string) {
		var out bytes.Buffer
		code, err := runInSandbox(ctx, worker.GatewayDriver{Driver: host.Driver{Root: t.TempDir()}, Tunnel: tunnel, Proxies: []worker.Proxy{gitProxy(t)}}, access, core.SandboxExec{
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
		access core.JobGrant
		ref    string
		want   string
	}{
		{"read-only grant", withGateways(core.JobGrant{Job: "i/n/1"}, "git"), "orc/test", "read only"},
		// git shows no body of a refused POST: the CP's reason is in its log
		{"other branch", pusher, "orc/other", ""},
		{"granted, but not a CP push branch", withGateways(core.JobGrant{Push: []core.PushRef{{Repo: "acme/app", Branch: "main"}}}, "git"), "main", ""},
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
	code, out = run(`curl -s -o /dev/null -w '%{http_code}' "$GIT_PROXY_URL/acme/app.git/info/refs?service=git-upload-pack"`)
	require.Equal(t, 0, code)
	require.Equal(t, "401", out)
	code, out = run(`curl -s -o /dev/null -w '%{http_code}' -u orc:wrong "$GIT_PROXY_URL/acme/app.git/info/refs?service=git-upload-pack"`)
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
    type: shell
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
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\nworkflows_dir: defs\n"+
		"plugins: { github: { api_url: \""+gh.String()+"\", token: env:DEV_GH_TOKEN, repos: [org/api], poll_interval: 1h } }\n"+
		"proxies: { git: { url: \""+gh.String()+"\", prepare: "+gitPrepareYAML(t, []string{"org/api"}, []string{"bot/"})+" } }\n"), 0o600))
	require.NoError(t, os.WriteFile(f.workerYAML, []byte("id: laptop\nroot: worker-root\nrepos: [org/api]\n"+
		"git_identity: { name: Bot Name, email: bot@example.com }\n"+
		"sandbox: { driver: firecracker, proxies: [{ name: git, env: \""+gitProxyEnv+"\" }] }\n"), 0o600))
	code, out, errOut := f.run(t, "--start", "build", "--input", "issue=ABC-1", "--exit")
	require.Contains(t, out, " success ", "code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	require.Equal(t, "vmcommit|Bot Name,bot@example.com,Bot Name,bot@example.com",
		gitRun(t, f.bare, "log", "-1", "--format=%s|%an,%ae,%cn,%ce", "bot/ABC-1"))
}

// gitProxyEnv is the env script of the git proxy: https://github.com/ remotes
// go through the gateway, with the token as basic auth.
const gitProxyEnv = "return { GIT_PROXY_URL: url, GIT_CONFIG_COUNT: '1', GIT_CONFIG_KEY_0: 'url.http://orc:' + token + '@' + url.replace('http://', '') + '/.insteadOf', GIT_CONFIG_VALUE_0: 'https://github.com/' }"

func gitProxy(t *testing.T) worker.Proxy {
	t.Helper()
	sc, err := script.Compile("git", worker.EnvParams, gitProxyEnv)
	require.NoError(t, err)
	return worker.Proxy{Name: "git", Env: worker.ScriptEnv(sc)}
}

// gitPrepare is the prepare script of a git proxy: git over smart HTTP of
// repos, pushes only to the branches below the pushBranches prefixes (and
// only where the job's access allows).
func gitPrepare(repos, pushBranches []string) string {
	r, _ := json.Marshal(repos)
	b, _ := json.Marshal(pushBranches)
	return "const repos = " + string(r) + ";\nconst pushBranches = " + string(b) + ";\n" + gitPrepareBody
}

// gitPrepareYAML is gitPrepare as a YAML string.
func gitPrepareYAML(t *testing.T, repos, pushBranches []string) string {
	t.Helper()
	b, err := json.Marshal(gitPrepare(repos, pushBranches))
	require.NoError(t, err)
	return string(b)
}

const gitPrepareBody = `
const m = /^\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+?)(?:\.git)?\/(info\/refs|git-upload-pack|git-receive-pack)$/.exec(req.path);
if (!m) refuse(req.path + " is not a git smart HTTP path");
const repo = m[1] + "/" + m[2];
const same = (a, b) => a.toLowerCase() === b.toLowerCase();
if (!repos.some(r => same(r, repo))) refuse("repository " + repo + " is not allowed");
const mayPush = grant.push.some(p => p.repo.toLowerCase() === repo.toLowerCase());
if (m[3] === "info/refs") {
  const svc = req.query.service;
  if (req.method !== "GET" || (svc !== "git-upload-pack" && svc !== "git-receive-pack")) refuse(req.method + " " + req.path);
  if (svc === "git-receive-pack" && !mayPush) refuse("push to " + repo + ": this access is read only");
} else {
  if (req.method !== "POST") refuse(req.method + " " + req.path);
  if (m[3] === "git-receive-pack") {
    if (!mayPush) refuse("push to " + repo + ": this access is read only");
    for (const ref of git.pushRefs(req)) {
      if (!ref.startsWith("refs/heads/")) refuse("push to " + repo + ": " + ref + " is not a branch");
      const b = ref.slice("refs/heads/".length);
      if (!pushBranches.some(p => b.startsWith(p) && b.length > p.length)) refuse("push to " + repo + ": branch " + b + " is not a push branch");
      if (!grant.push.some(p => p.repo.toLowerCase() === repo.toLowerCase() && p.branch === b)) refuse("push to " + repo + ": branch " + b + " is not this access's");
    }
  }
}
req.path = "/" + repo + ".git/" + m[3];
req.headers["Authorization"] = "Basic " + btoa("x-access-token:" + github.token());
`

// withGateways grants the access the named gateways: proxies (without
// settings) and the tool server.
func withGateways(a core.JobGrant, gateways ...string) core.JobGrant {
	for _, g := range gateways {
		if g == core.ToolServer {
			a.Tools = true
			continue
		}
		if a.Access == nil {
			a.Access = map[string]map[string]any{}
		}
		a.Access[g] = map[string]any{}
	}
	return a
}
