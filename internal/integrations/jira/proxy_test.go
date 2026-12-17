package jira_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/jira"
	"orc/internal/plugin"
)

func buildProxy(t *testing.T, email string) cp.Proxy {
	t.Helper()
	return buildProxyConfig(t, "base_url: 'https://j.example/sub/'", email)
}

func buildProxyConfig(t *testing.T, urls, email string) cp.Proxy {
	t.Helper()
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	e := newEnv(t)
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)},
		yamlDecoder("{"+urls+", email: '"+email+"', token: 'env:JIRA_TOKEN'}"))
	require.NoError(t, err)
	require.Equal(t, []string{jira.ProxyName}, jira.Plugin().Offline(nil).ProxyNames)
	px := built.Proxies[jira.ProxyName]
	require.NotNil(t, px)
	return px
}

func prepare(px cp.Proxy, method, target string) (*http.Request, error) {
	req := httptest.NewRequest(method, target, nil)
	return req, px.Prepare(context.Background(), "worker", core.SandboxAccess{}, req)
}

func TestProxyAllowed(t *testing.T) {
	px := buildProxy(t, "env:JIRA_EMAIL")
	for _, tc := range []struct{ method, target string }{
		{"GET", "/rest/api/3/issue/PROJ-1"},
		{"PUT", "/rest/api/3/issue/PROJ-1"},
		{"GET", "/rest/api/3/issue/PROJ-1/comment?startAt=0"},
		{"POST", "/rest/api/3/issue/AB_C2-123/comment"},
		{"GET", "/rest/api/3/issue/PROJ-1/editmeta"},
	} {
		req, err := prepare(px, tc.method, tc.target)
		require.NoError(t, err, tc.method+" "+tc.target)
		require.Equal(t, "j.example", req.URL.Host)
		require.Equal(t, "https", req.URL.Scheme)
		require.Equal(t, "j.example", req.Host)
		u, p, ok := req.BasicAuth()
		require.True(t, ok)
		require.Equal(t, "me@x", u)
		require.Equal(t, "tok", p)
	}
	req, err := prepare(px, "GET", "/rest/api/3/issue/PROJ-1")
	require.NoError(t, err)
	require.Equal(t, "/sub/rest/api/3/issue/PROJ-1", req.URL.Path)
}

func TestProxyRefused(t *testing.T) {
	px := buildProxy(t, "env:JIRA_EMAIL")
	for _, tc := range []struct{ method, target string }{
		{"DELETE", "/rest/api/3/issue/PROJ-1"},
		{"GET", "/rest/api/3/field"},
		{"GET", "/rest/api/3/issue/bulk"},
		{"GET", "/rest/api/3/issue/X/transitions"},
		{"GET", "/rest/api/3/issue/PROJ-1/transitions"},
		{"GET", "/rest/api/3/issue/../field"},
		{"GET", "/rest/api/3/issue/PROJ-1/../../field"},
		{"GET", "/rest/api/3/issue/PROJ-1%2Fcomment"},
		{"GET", "/rest/api/3/issue/PROJ-1/"},
		{"GET", "/rest/api/3/search/jql"},
		{"PUT", "/rest/api/3/issue/PROJ-1/comment"},
		{"GET", "/rest/api/2/issue/PROJ-1"},
		{"GET", "/other"},
	} {
		_, err := prepare(px, tc.method, tc.target)
		require.ErrorIs(t, err, cp.ErrRefused, tc.method+" "+tc.target)
	}
}

func TestProxyUnresolvedSecretIsScriptFailure(t *testing.T) {
	px := buildProxy(t, "env:JIRA_NOT_SET_ANYWHERE")
	_, err := prepare(px, "GET", "/rest/api/3/issue/PROJ-1")
	require.Error(t, err)
	require.ErrorIs(t, err, cp.ErrScript)
	require.False(t, errors.Is(err, cp.ErrRefused))
}

func TestProxyAPIURL(t *testing.T) {
	px := buildProxyConfig(t, "base_url: 'https://acme.atlassian.net', api_url: 'https://api.atlassian.com/ex/jira/cloud-1/'", "env:JIRA_EMAIL")
	req, err := prepare(px, "GET", "/rest/api/3/issue/PROJ-1")
	require.NoError(t, err)
	require.Equal(t, "api.atlassian.com", req.URL.Host)
	require.Equal(t, "/ex/jira/cloud-1/rest/api/3/issue/PROJ-1", req.URL.Path)
}

func TestProxyDefaultsToBaseURL(t *testing.T) {
	px := buildProxyConfig(t, "base_url: 'https://acme.atlassian.net'", "env:JIRA_EMAIL")
	req, err := prepare(px, "GET", "/rest/api/3/issue/PROJ-1")
	require.NoError(t, err)
	require.Equal(t, "acme.atlassian.net", req.URL.Host)
}

func TestScriptClient(t *testing.T) {
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	t.Setenv("JIRA_HOOK", "h")
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do")
	off := jira.Plugin().Offline(nil)
	require.True(t, off.HasScriptClients)
	require.Empty(t, off.ScriptClients)
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)},
		yamlDecoder("{base_url: "+e.fj.Server().URL+", email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN', webhook_token: 'env:JIRA_HOOK'}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, jira.Plugin(), built)
	require.Equal(t, "env:JIRA_HOOK", built.HookSecret)
	require.Equal(t, []string{jira.ProxyName}, off.ProxyNames)
	require.Len(t, built.Proxies, 1)
	cl := built.ScriptClients["jira"]
	require.NotNil(t, cl)

	do := func(method, target, body string) (*http.Response, error) {
		req := httptest.NewRequest(method, target, nil)
		if err := cl.Prepare(context.Background(), "", core.SandboxAccess{}, req); err != nil {
			return nil, err
		}
		out, err := http.NewRequest(method, req.URL.String(), strings.NewReader(body))
		require.NoError(t, err)
		out.Header = req.Header
		out.Header.Set("Content-Type", "application/json")
		return http.DefaultClient.Do(out)
	}
	resp, err := do("POST", "/rest/api/3/search/jql", `{"jql":"project = ABC"}`)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	resp, err = do("PUT", "/rest/api/3/issue/ABC-1", `{"fields":{}}`)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Less(t, resp.StatusCode, 300)

	for _, target := range []string{"/rest/api/3/../x", "/rest/api/3/issue/ABC-1%2Fcomment", "/rest/%2e%2e/x"} {
		_, err := do("GET", target, "")
		require.ErrorIs(t, err, cp.ErrRefused, target)
	}
}
