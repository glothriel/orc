package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/github"
	"orc/internal/plugin"
)

func buildProxies(t *testing.T) map[string]cp.Proxy {
	t.Helper()
	t.Setenv("GH_TOK", "pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/*]}"))
	require.NoError(t, err)
	require.ElementsMatch(t, github.Plugin().Offline(nil).ProxyNames, keys(c.Proxies))
	return c.Proxies
}

func keys(m map[string]cp.Proxy) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

func pushBody(refs ...string) string {
	var b strings.Builder
	for i, r := range refs {
		line := "0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 " + r
		if i == 0 {
			line += "\x00report-status"
		}
		b.WriteString(pkt(line))
	}
	return b.String() + "0000PACK"
}

func prep(px cp.Proxy, method, target, body string, access core.JobGrant) (*http.Request, error) {
	return prepAt("github.com", px, method, target, body, access)
}

// prepAt is prep for a request to host, as the control plane sets it.
func prepAt(host string, px cp.Proxy, method, target, body string, access core.JobGrant) (*http.Request, error) {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.URL.Host = host
	return req, px.Prepare(context.Background(), "worker", access, req)
}

func gitAccess(settings map[string]any, repos []string, push ...core.PushRef) core.JobGrant {
	return core.JobGrant{Access: map[string]map[string]any{"github": settings}, Repos: repos, Push: push}
}

func TestGitProxy(t *testing.T) {
	px := buildProxies(t)["github"]
	own := gitAccess(nil, []string{"Org/Api"}, core.PushRef{Repo: "org/api", Branch: "orc/x"})

	req, err := prep(px, "GET", "/org/api/info/refs?service=git-upload-pack", "", own)
	require.NoError(t, err)
	require.Equal(t, "github.com", req.URL.Host)
	require.Equal(t, "/org/api.git/info/refs", req.URL.Path)
	require.Equal(t, "Basic eC1hY2Nlc3MtdG9rZW46cGF0", req.Header.Get("Authorization"))

	_, err = prep(px, "POST", "/org/api.git/git-upload-pack", "", own)
	require.NoError(t, err)
	_, err = prep(px, "GET", "/org/api/info/refs?service=git-receive-pack", "", own)
	require.NoError(t, err)

	req, err = prep(px, "POST", "/org/api/git-receive-pack", pushBody("refs/heads/orc/x"), own)
	require.NoError(t, err)
	b := make([]byte, 8)
	n, _ := req.Body.Read(b)
	require.Equal(t, 8, n, "the body stays readable")

	for name, tc := range map[string]struct {
		method, target, body string
		access               core.JobGrant
	}{
		"other path post": {"POST", "/org/api/issues", "", own},
		"get on service":  {"GET", "/org/api/git-upload-pack", "", own},
		"post on refs":    {"POST", "/org/api/info/refs?service=git-upload-pack", "", own},
		"bad service":     {"GET", "/org/api/info/refs?service=x", "", own},
		"foreign push":    {"GET", "/evil/other/info/refs?service=git-receive-pack", "", own},
		"read only":       {"GET", "/org/api/info/refs?service=git-receive-pack", "", gitAccess(nil, []string{"org/api"})},
		"push no branch":  {"POST", "/org/api/git-receive-pack", pushBody("refs/heads/other"), own},
		"push tag":        {"POST", "/org/api/git-receive-pack", pushBody("refs/tags/v1"), own},
		"push second ref": {"POST", "/org/api/git-receive-pack", pushBody("refs/heads/orc/x", "refs/heads/main"), own},
		"push no body":    {"POST", "/org/api/git-receive-pack", "", own},
		"read of other":   {"GET", "/org/other/info/refs?service=git-upload-pack", "", gitAccess(map[string]any{"read": []any{"org/x"}}, nil)},
		"read of pattern": {"GET", "/other/y/info/refs?service=git-upload-pack", "", gitAccess(map[string]any{"read": []any{"org/*"}}, nil)},
		"push by pattern": {"GET", "/org/z/info/refs?service=git-receive-pack", "", gitAccess(map[string]any{"read": []any{"org/*"}}, nil)},
		"bad settings":    {"GET", "/org/api/info/refs?service=git-upload-pack", "", gitAccess(map[string]any{"bogus": 1}, []string{"org/api"})},
	} {
		_, err := prep(px, tc.method, tc.target, tc.body, tc.access)
		require.ErrorIs(t, err, cp.ErrRefused, name)
	}

	// a tag grant accepts exactly its tag of its repository
	tagged := gitAccess(nil, []string{"org/api"}, core.PushRef{Repo: "org/api", Tag: "v1.2.0"})
	_, err = prep(px, "GET", "/org/api/info/refs?service=git-receive-pack", "", tagged)
	require.NoError(t, err)
	_, err = prep(px, "POST", "/org/api/git-receive-pack", pushBody("refs/tags/v1.2.0"), tagged)
	require.NoError(t, err)
	_, err = prep(px, "POST", "/org/api/git-receive-pack", pushBody("refs/tags/v9"), tagged)
	require.ErrorIs(t, err, cp.ErrRefused)
	require.ErrorContains(t, err, "v9")
	_, err = prep(px, "POST", "/org/api/git-receive-pack", pushBody("refs/heads/v1.2.0"), tagged)
	require.ErrorIs(t, err, cp.ErrRefused)
	// an invalid entry matches no push
	for _, bad := range []core.PushRef{{Repo: "org/api", Branch: "x", Tag: "v1"}, {Repo: "org/api"}} {
		inv := gitAccess(nil, []string{"org/api"}, bad)
		_, err = prep(px, "GET", "/org/api/info/refs?service=git-receive-pack", "", inv)
		require.ErrorIs(t, err, cp.ErrRefused)
		_, err = prep(px, "POST", "/org/api/git-receive-pack", pushBody("refs/tags/v1"), inv)
		require.ErrorIs(t, err, cp.ErrRefused)
	}

	// settings: read adds a repository inside the ceiling, push a branch
	set := gitAccess(map[string]any{"read": []any{"Org/Lib"}, "push": []any{map[string]any{"repo": "org/lib", "branch": "feat"}}}, nil)
	_, err = prep(px, "GET", "/org/lib/info/refs?service=git-upload-pack", "", set)
	require.NoError(t, err)
	_, err = prep(px, "POST", "/org/lib/git-receive-pack", pushBody("refs/heads/feat"), set)
	require.NoError(t, err)
	_, err = prep(px, "POST", "/org/lib/git-receive-pack", pushBody("refs/heads/main"), set)
	require.ErrorIs(t, err, cp.ErrRefused)
	// push alone allows the push; a fetch needs no read
	pushOnly := gitAccess(map[string]any{"push": []any{map[string]any{"repo": "org/lib", "branch": "feat"}}}, nil)
	_, err = prep(px, "GET", "/org/lib/info/refs?service=git-receive-pack", "", pushOnly)
	require.NoError(t, err)
	_, err = prep(px, "POST", "/org/lib/git-receive-pack", pushBody("refs/heads/feat"), pushOnly)
	require.NoError(t, err)
	_, err = prep(px, "GET", "/org/lib/info/refs?service=git-upload-pack", "", pushOnly)
	require.NoError(t, err)
	// a fetch is not limited by plugins.github.repos, with or without read
	_, err = prep(px, "GET", "/evil/lib/info/refs?service=git-upload-pack", "", gitAccess(nil, nil))
	require.NoError(t, err)
	_, err = prep(px, "GET", "/evil/lib/info/refs?service=git-upload-pack", "", gitAccess(map[string]any{"read": []any{"evil/*"}}, nil))
	require.NoError(t, err)
	_, err = prep(px, "GET", "/org/any/info/refs?service=git-upload-pack", "", gitAccess(map[string]any{"read": []any{"org/*"}}, nil))
	require.NoError(t, err)
	// a push is: the repository must be the workspace's own or inside the repos
	_, err = prep(px, "GET", "/evil/lib/info/refs?service=git-receive-pack", "", gitAccess(map[string]any{"push": []any{map[string]any{"repo": "evil/lib", "branch": "b"}}}, nil))
	require.ErrorIs(t, err, cp.ErrRefused)
}

func TestGitProxyHosts(t *testing.T) {
	px := buildProxies(t)["github"]
	acc := gitAccess(nil, []string{"org/api"})

	// no host: refused
	req := httptest.NewRequest("GET", "/org/api/info/refs?service=git-upload-pack", nil)
	require.ErrorIs(t, px.Prepare(context.Background(), "w", acc, req), cp.ErrRefused)
	require.ErrorContains(t, px.Prepare(context.Background(), "w", acc, req), "no host")
	_, err := prepAt("example.com", px, "GET", "/x", "", acc)
	require.ErrorIs(t, err, cp.ErrRefused)

	// a download outside git goes without a credential; other methods are refused
	for _, target := range []string{"/org/api/releases/download/v1/x.tgz", "/org/api/archive/refs/heads/main.tar.gz", "/pub/lib"} {
		for _, m := range []string{"GET", "HEAD"} {
			r, err := prep(px, m, target, "", acc)
			require.NoError(t, err, target)
			require.Empty(t, r.Header.Get("Authorization"))
			require.Equal(t, "github.com", r.URL.Host)
		}
		_, err := prep(px, "POST", target, "", acc)
		require.ErrorIs(t, err, cp.ErrRefused, target)
		_, err = prep(px, "PUT", target, "", acc)
		require.ErrorIs(t, err, cp.ErrRefused, target)
	}

	// API and raw: a personal access token reads only
	for _, host := range []string{"api.github.com", "raw.githubusercontent.com"} {
		r, err := prepAt(host, px, "GET", "/repos/org/api", "", acc)
		require.NoError(t, err)
		require.Equal(t, "Bearer pat", r.Header.Get("Authorization"))
		_, err = prepAt(host, px, "HEAD", "/repos/org/api", "", acc)
		require.NoError(t, err)
		for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			_, err = prepAt(host, px, m, "/repos/org/api", "", acc)
			require.ErrorIs(t, err, cp.ErrRefused, host+m)
			require.ErrorContains(t, err, "personal access token")
		}
	}
}

func TestActionsProxy(t *testing.T) {
	px := buildProxies(t)["github/actions"]
	acc := core.JobGrant{Access: map[string]map[string]any{"github/actions": {"repo": "Org/Api"}}}
	for _, target := range []string{"/repos/org/api/actions/runs/12/jobs?per_page=100&page=1", "/repos/org/api/actions/jobs/7/logs"} {
		req, err := prep(px, "GET", target, "", acc)
		require.NoError(t, err, target)
		require.Equal(t, "Bearer pat", req.Header.Get("Authorization"))
		require.NotEqual(t, "example.com", req.URL.Host)
	}
	for name, tc := range map[string]struct {
		method, target string
		access         core.JobGrant
	}{
		"post":        {"POST", "/repos/org/api/actions/jobs/7/logs", acc},
		"other repo":  {"GET", "/repos/org/other/actions/jobs/7/logs", acc},
		"other path":  {"GET", "/repos/org/api/pulls", acc},
		"rerun":       {"GET", "/repos/org/api/actions/runs/1/rerun", acc},
		"no settings": {"GET", "/repos/org/api/actions/jobs/7/logs", core.JobGrant{}},
		"outside repos": {"GET", "/repos/evil/x/actions/jobs/7/logs",
			core.JobGrant{Access: map[string]map[string]any{"github/actions": {"repo": "evil/x"}}}},
	} {
		_, err := prep(px, tc.method, tc.target, "", tc.access)
		require.ErrorIs(t, err, cp.ErrRefused, name)
	}
}

func TestCheckAccess(t *testing.T) {
	ep, ok := github.Plugin().(plugin.AccessPlugin)
	require.True(t, ok)
	cfg := yamlDecoder("{repos: [org/*]}")
	list := func(s string) map[string]any {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(s), &m))
		return m
	}
	require.NoError(t, ep.CheckAccess(cfg, "github", list(`{"read":["org/a"],"push":[{"repo":"org/a","branch":"x"}]}`)))
	require.NoError(t, ep.CheckAccess(nil, "github", list(`{"read":["any/a"]}`)))
	require.NoError(t, ep.CheckAccess(cfg, "github", list(`{"read":["other/a","org/*"],"permissions":{"contents":"write"}}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"permissions":{"contents":"rw"}}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"read":["other/*x"]}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"push":[{"repo":"other/a","branch":"x"}]}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"push":[{"repo":"org/a"}]}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"read":"org/a"}`)))
	require.Error(t, ep.CheckAccess(cfg, "github", list(`{"bogus":1}`)))
	require.NoError(t, ep.CheckAccess(cfg, "github/actions", list(`{"repo":"org/a"}`)))
	require.Error(t, ep.CheckAccess(cfg, "github/actions", list(`{"repo":"other/a"}`)))
	require.Error(t, ep.CheckAccess(cfg, "github/actions", list(`{}`)))
	require.Error(t, ep.CheckAccess(cfg, "jira", nil))
}

func TestRetryProxy(t *testing.T) {
	px := buildProxies(t)
	repeatable := []struct {
		method, target string
		want           bool
	}{
		{"GET", "/org/r.git/info/refs?service=git-upload-pack", true},
		{"POST", "/org/r.git/git-upload-pack", true},
		{"POST", "/org/r.git/git-receive-pack", false},
		{"GET", "/repos/org/r/actions/runs/1/jobs", false},
		{"GET", "/other", false},
	}
	for _, name := range []string{"github", github.ActionsProxy} {
		rp, ok := px[name].(cp.RetryProxy)
		require.True(t, ok, name)
		for _, c := range repeatable {
			if name == github.ActionsProxy && c.want {
				continue
			}
			req := httptest.NewRequest(c.method, c.target, nil)
			require.Equal(t, c.want, rp.Repeatable(req), name+" "+c.method+" "+c.target)
		}
		limited := []struct {
			status int
			hdr    map[string]string
			want   bool
		}{
			{403, map[string]string{"Retry-After": "5"}, true},
			{429, map[string]string{"X-Ratelimit-Remaining": "0"}, true},
			{403, map[string]string{"X-Ratelimit-Remaining": "7"}, false},
			{403, nil, false},
			{200, map[string]string{"Retry-After": "5"}, false},
		}
		for _, c := range limited {
			resp := &http.Response{StatusCode: c.status, Header: http.Header{}}
			for k, v := range c.hdr {
				resp.Header.Set(k, v)
			}
			require.Equal(t, c.want, rp.RateLimited(resp), fmt.Sprint(name, c))
		}
	}
}

func TestScriptClient(t *testing.T) {
	t.Setenv("GH_TOK", "pat")
	e := newEnv(t)
	c, err := github.Plugin().Build(plugin.PluginDeps{Clock: e.clock}, yamlDecoder("{api_url: "+e.gh.Server().URL+", token: env:GH_TOK, repos: [org/*], webhook_secret: env:GH_TOK}"))
	require.NoError(t, err)
	require.Equal(t, "env:GH_TOK", c.HookSecret)
	require.True(t, github.Plugin().Offline(nil).HasScriptClients)
	px := c.ScriptClients["github"]
	require.NotNil(t, px)
	for _, tc := range []struct{ method, target string }{{"GET", "/search/issues?q=x"}, {"POST", "/graphql"}} {
		req, err := prep(px, tc.method, tc.target, "", core.JobGrant{})
		require.NoError(t, err)
		require.Equal(t, strings.TrimPrefix(e.gh.Server().URL, "http://"), req.URL.Host)
		require.Equal(t, "Bearer pat", req.Header.Get("Authorization"))
	}
	for _, p := range []string{"search/issues", "/repos/../user", "//evil/x"} {
		req := httptest.NewRequest("GET", "/x", nil)
		req.URL.Path = p
		require.ErrorIs(t, px.Prepare(context.Background(), "w", core.JobGrant{}, req), cp.ErrRefused, p)
	}
	_, err = prep(px, "GET", "/a/%2e%2e/b", "", core.JobGrant{})
	require.ErrorIs(t, err, cp.ErrRefused)
}
