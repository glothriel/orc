package cp_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
)

func static(v string) cp.Credential {
	return func(context.Context) (string, error) { return v, nil }
}

// upstream records the last request it got.
func upstream(t *testing.T) (*url.URL, chan *http.Request) {
	t.Helper()
	got := make(chan *http.Request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		got <- r
		if strings.HasSuffix(r.URL.Path, "/redirect") || strings.HasSuffix(r.URL.Path, "/logs") {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok:" + string(b)))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u, got
}

func call(t *testing.T, e *cp.Egress, service, method, target, body string, hdr map[string]string) (int, string) {
	t.Helper()
	return callAs(t, e, core.SandboxAccess{}, service, method, target, body, hdr)
}

func callAs(t *testing.T, e *cp.Egress, access core.SandboxAccess, service, method, target, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := e.Egress(context.Background(), "e1", service, access, req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(b)
}

func TestEgressHTTPUpstream(t *testing.T) {
	base, got := upstream(t)
	base.Path = "/api"
	e := cp.NewEgress(map[string]cp.Upstream{
		"anthropic": cp.HTTPUpstream{Base: base, Header: "X-Api-Key", Credential: static("real-key"), Headers: map[string]string{"Anthropic-Beta": "b1"}},
		"openai":    cp.HTTPUpstream{Base: base, Header: "Authorization", Prefix: "Bearer ", Credential: static("real-openai")},
	}, nil, nil)

	code, body := call(t, e, "anthropic", http.MethodPost, "/v1/messages?beta=true", "hello",
		map[string]string{"X-Api-Key": "sandbox-token", "Authorization": "Bearer sandbox-token", "Anthropic-Version": "2023-06-01", "Connection": "close"})
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "ok:hello", body)
	r := <-got
	require.Equal(t, "/api/v1/messages", r.URL.Path)
	require.Equal(t, "beta=true", r.URL.RawQuery)
	require.Equal(t, "real-key", r.Header.Get("X-Api-Key"))
	require.Empty(t, r.Header.Get("Authorization"), "the sandbox's credentials never leave")
	require.Equal(t, "2023-06-01", r.Header.Get("Anthropic-Version"))
	require.Equal(t, "b1", r.Header.Get("Anthropic-Beta"))

	code, _ = call(t, e, "openai", http.MethodGet, "/v1/models", "", map[string]string{"Authorization": "Bearer sandbox-token"})
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "Bearer real-openai", (<-got).Header.Get("Authorization"))

	// redirects reach the caller
	code, _ = call(t, e, "openai", http.MethodGet, "/redirect", "", nil)
	require.Equal(t, http.StatusFound, code)
	<-got

	code, body = call(t, e, "nope", http.MethodGet, "/", "", nil)
	require.Equal(t, http.StatusNotFound, code)
	require.Contains(t, body, `no service "nope"`)
}

func TestEgressUpstreamDown(t *testing.T) {
	e := cp.NewEgress(map[string]cp.Upstream{
		"x": cp.HTTPUpstream{Base: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}, Header: "X-Api-Key", Credential: static("k")},
	}, nil, nil)
	code, _ := call(t, e, "x", http.MethodGet, "/", "", nil)
	require.Equal(t, http.StatusBadGateway, code)
}

func TestEgressGitUpstream(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Upstream{
		"git": cp.GitUpstream{Base: base, Token: static("gh-token"), Repos: []string{"acme/app", "tools/*"}},
	}, nil, nil)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:gh-token"))

	code, _ := call(t, e, "git", http.MethodGet, "/acme/app.git/info/refs?service=git-upload-pack", "", map[string]string{"Authorization": "Basic c2FuZGJveA=="})
	require.Equal(t, http.StatusOK, code)
	r := <-got
	require.Equal(t, "/acme/app.git/info/refs", r.URL.Path)
	require.Equal(t, basic, r.Header.Get("Authorization"))

	// without .git, other owner by wildcard, case-insensitive
	code, _ = call(t, e, "git", http.MethodPost, "/Tools/Lib/git-upload-pack", "0000", nil)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "/Tools/Lib.git/git-upload-pack", (<-got).URL.Path)

	for _, c := range []struct{ method, target string }{
		{http.MethodGet, "/acme/other.git/info/refs?service=git-upload-pack"}, // not allowed
		{http.MethodGet, "/acme/app.git/info/refs"},                           // dumb HTTP
		{http.MethodGet, "/acme/app.git/git-upload-pack"},                     // wrong method
		{http.MethodGet, "/repos/acme/app/issues"},                            // not git
		{http.MethodGet, "/acme/app.git/info/refs/../../other.git/info/refs?service=git-upload-pack"},
	} {
		code, body := call(t, e, "git", c.method, c.target, "", nil)
		require.Equal(t, http.StatusForbidden, code, c.target)
		require.Contains(t, body, "refused", c.target)
	}
	require.Empty(t, got)
}

func TestEgressActionsUpstream(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Upstream{
		"actions": cp.ActionsUpstream{Base: base, Token: static("gh-token"), Repos: []string{"acme/app", "tools/*"}},
	}, nil, nil)

	code, _ := call(t, e, "actions", http.MethodGet, "/repos/acme/app/actions/runs/42/jobs?per_page=100", "", map[string]string{"Authorization": "Bearer sandbox"})
	require.Equal(t, http.StatusOK, code)
	r := <-got
	require.Equal(t, "/repos/acme/app/actions/runs/42/jobs", r.URL.Path)
	require.Equal(t, "per_page=100", r.URL.RawQuery)
	require.Equal(t, "Bearer gh-token", r.Header.Get("Authorization"))
	require.Equal(t, "application/vnd.github+json", r.Header.Get("Accept"))
	require.NotEmpty(t, r.Header.Get("X-GitHub-Api-Version"))

	// the logs redirect reaches the caller unfollowed
	code, _ = call(t, e, "actions", http.MethodGet, "/repos/Tools/Lib/actions/jobs/7/logs", "", nil)
	require.Equal(t, http.StatusFound, code)
	require.Equal(t, "/repos/Tools/Lib/actions/jobs/7/logs", (<-got).URL.Path)
	require.Empty(t, got, "the redirect target was not requested")

	for _, c := range []struct{ method, target string }{
		{http.MethodGet, "/repos/acme/other/actions/runs/42/jobs"},   // repository not allowed
		{http.MethodPost, "/repos/acme/app/actions/runs/42/jobs"},    // method
		{http.MethodGet, "/repos/acme/app/actions/runs/42"},          // other path
		{http.MethodGet, "/repos/acme/app/actions/runs/42/rerun"},    // other path
		{http.MethodGet, "/repos/acme/app/actions/jobs/x/logs"},      // not a number
		{http.MethodGet, "/repos/acme/app/issues"},                   // not actions
		{http.MethodGet, "/repos/../../actions/jobs/1/logs"},         // traversal
		{http.MethodGet, "/repos/acme/app/actions/jobs/7/logs/more"}, // suffix
	} {
		code, body := call(t, e, "actions", c.method, c.target, "", nil)
		require.Equal(t, http.StatusForbidden, code, c.target)
		require.Contains(t, body, "refused", c.target)
	}
	require.Empty(t, got)
}

// pkt is a pkt-line.
func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

const (
	zero = "0000000000000000000000000000000000000000"
	oid  = "1111111111111111111111111111111111111111"
)

// TestEgressGitPush: a push needs an access that may push, and updates
// only branches both the access and the CP's push branches allow.
func TestEgressGitPush(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Upstream{
		"git": cp.GitUpstream{Base: base, Token: static("gh-token"), Repos: []string{"acme/*"}, PushBranches: []string{"bot/*", "release"}},
	}, nil, nil)
	pusher := core.SandboxAccess{Job: "i/n/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "bot/1"}, {Repo: "acme/app", Branch: "main"}}}
	update := func(ref string) string { return zero + " " + oid + " " + ref }
	push := pkt(update("refs/heads/bot/1")+"\x00report-status side-band-64k\n") + "0000" + "PACKDATA"

	// read only: fetching works, pushing does not
	code, body := call(t, e, "git", http.MethodGet, "/acme/app.git/info/refs?service=git-receive-pack", "", nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, body, "read only")
	code, _ = call(t, e, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Empty(t, got)

	// the access's branch: the body goes on whole
	code, _ = callAs(t, e, pusher, "git", http.MethodGet, "/acme/app.git/info/refs?service=git-receive-pack", "", nil)
	require.Equal(t, http.StatusOK, code)
	<-got
	code, body = callAs(t, e, pusher, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "ok:"+push, body)
	<-got
	code, _ = callAs(t, e, pusher, "git", http.MethodPost, "/acme/app.git/git-receive-pack",
		pkt("shallow "+oid)+pkt(update("refs/heads/bot/1")+"\x00caps")+pkt(oid+" "+zero+" refs/heads/bot/1")+"0000", nil)
	require.Equal(t, http.StatusOK, code, "shallow lines and deletes of the own branch")
	<-got

	for _, c := range []struct{ name, repo, body, want string }{
		{"other branch", "acme/app", pkt(update("refs/heads/bot/2")+"\x00caps") + "0000", "not this access's"},
		{"one bad among good", "acme/app", pkt(update("refs/heads/bot/1")+"\x00caps") + pkt(update("refs/heads/bot/2")) + "0000", "bot/2"},
		{"default branch, granted but not a CP push branch", "acme/app", pkt(update("refs/heads/main")+"\x00caps") + "0000", "push branches"},
		{"tag", "acme/app", pkt(update("refs/tags/v1")+"\x00caps") + "0000", "not a branch"},
		{"other repository", "acme/lib", pkt(update("refs/heads/bot/1")+"\x00caps") + "0000", "read only"},
		{"no commands", "acme/app", "0000", "no ref updates"},
		{"garbage", "acme/app", "zzzz", "pkt-line length"},
		{"truncated", "acme/app", "0040abc", "malformed"},
		{"push cert", "acme/app", pkt("push-cert\x00caps") + "0000", "not a ref update"},
	} {
		code, body := callAs(t, e, pusher, "git", http.MethodPost, "/"+c.repo+".git/git-receive-pack", c.body, nil)
		require.Equal(t, http.StatusForbidden, code, c.name)
		require.Contains(t, body, c.want, c.name)
	}
	code, body = callAs(t, e, pusher, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, map[string]string{"Content-Encoding": "gzip"})
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, body, "Content-Encoding")
	require.Empty(t, got)
}

func TestCheckPushBranches(t *testing.T) {
	require.NoError(t, cp.CheckPushBranches([]string{"bot/*", "orc/x/*", "release"}))
	for _, bad := range []string{"", "*", "/*", "bot*", "b*t/x", "bot/*/x"} {
		require.ErrorIs(t, cp.CheckPushBranches([]string{bad}), core.ErrInvalidInput, bad)
	}
}

func TestPushAllowed(t *testing.T) {
	repos, branches := []string{"acme/*", "o/r"}, []string{"orc/*", "bot"}
	for _, tc := range []struct {
		repo, branch string
		want         bool
	}{
		{"acme/app", "orc/x", true},
		{"ACME/App", "bot", true},
		{"o/r", "orc/a/b", true},
		{"acme/app", "main", false},
		{"acme/app", "orc/", false},
		{"other/app", "orc/x", false},
		{"o/other", "bot", false},
	} {
		require.Equal(t, tc.want, cp.PushAllowed(repos, branches, tc.repo, tc.branch), tc.repo+" "+tc.branch)
	}
	require.False(t, cp.PushAllowed(repos, nil, "acme/app", "orc/x"))
	require.False(t, cp.PushAllowed(nil, branches, "acme/app", "orc/x"))
}
