package jira_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/jira"
	"orc/internal/plugin"
)

// accessSite is a Jira that records its requests.
type accessSite struct {
	mu     sync.Mutex
	paths  []string
	myself int
	search func(w http.ResponseWriter)
}

func (s *accessSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	switch r.URL.Path {
	case "/rest/api/3/myself":
		w.WriteHeader(s.myself)
	case "/rest/api/3/search/jql":
		if s.search != nil {
			s.search(w)
			return
		}
		_, _ = w.Write([]byte(`{"issues":[]}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *accessSite) count(p string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, x := range s.paths {
		if x == p {
			n++
		}
	}
	return n
}

func buildAccess(t *testing.T, site *accessSite) (plugin.Contribution, *env) {
	t.Helper()
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	t.Setenv("JIRA_EMAIL", "me@x")
	t.Setenv("JIRA_TOKEN", "tok")
	e := newEnv(t)
	built, err := jira.Plugin().Build(plugin.PluginDeps{Clock: e.clock, Secrets: newResolver(t, e)},
		yamlDecoder("{base_url: "+srv.URL+", email: 'env:JIRA_EMAIL', token: 'env:JIRA_TOKEN'}"))
	require.NoError(t, err)
	return built, e
}

func TestAnonymousSearchIsAnError(t *testing.T) {
	site := &accessSite{myself: 401}
	built, _ := buildAccess(t, site)
	_, _, err := built.Source.(*jira.Source).Changed(context.Background(), core.PollCursor{})
	require.ErrorIs(t, err, core.ErrUnauthorized)
	require.Contains(t, err.Error(), "api_url")
	require.Contains(t, err.Error(), "me@x")
}

func TestClientWithoutAccessSearchesAsBefore(t *testing.T) {
	site := &accessSite{myself: 401}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	c := jira.NewClient(srv.URL, "me@x", "tok", nil)
	_, err := c.Search(context.Background(), "", "project = A", "", nil, 10, "")
	require.NoError(t, err)
	require.Zero(t, site.count("GET /rest/api/3/myself"))
}

func TestSearchChecksBeforeRunning(t *testing.T) {
	site := &accessSite{myself: 401}
	built, _ := buildAccess(t, site)
	_, _, err := built.Source.(*jira.Source).Changed(context.Background(), core.PollCursor{})
	require.ErrorIs(t, err, core.ErrUnauthorized)
	require.Zero(t, site.count("POST /rest/api/3/search/jql"))
}

func TestAccessCache(t *testing.T) {
	site := &accessSite{myself: 200}
	built, e := buildAccess(t, site)
	src := built.Source.(*jira.Source)
	ctx := context.Background()
	for range 3 {
		_, _, err := src.Changed(ctx, core.PollCursor{})
		require.NoError(t, err)
	}
	require.Equal(t, 1, site.count("GET /rest/api/3/myself"))
	e.clock.Advance(6 * time.Minute)
	_, _, err := src.Changed(ctx, core.PollCursor{})
	require.NoError(t, err)
	require.Equal(t, 2, site.count("GET /rest/api/3/myself"))
}

func TestAccessFailureIsNotCached(t *testing.T) {
	site := &accessSite{myself: 401}
	built, _ := buildAccess(t, site)
	src := built.Source.(*jira.Source)
	for range 2 {
		_, _, err := src.Changed(context.Background(), core.PollCursor{})
		require.ErrorIs(t, err, core.ErrUnauthorized)
	}
	require.Equal(t, 2, site.count("GET /rest/api/3/myself"))
	site.mu.Lock()
	site.myself = 200
	site.mu.Unlock()
	_, _, err := src.Changed(context.Background(), core.PollCursor{})
	require.NoError(t, err)
}

func TestScopeMismatchNamesMethodAndPath(t *testing.T) {
	site := &accessSite{myself: 200, search: func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":401,"message":"Unauthorized; scope does not match"}`))
	}}
	built, _ := buildAccess(t, site)
	_, _, err := built.Source.(*jira.Source).Changed(context.Background(), core.PollCursor{})
	require.ErrorIs(t, err, core.ErrUnauthorized)
	require.Contains(t, err.Error(), "scope")
	require.Contains(t, err.Error(), "POST")
	require.Contains(t, err.Error(), "/rest/api/3/search/jql")
}

func TestProxySearchFailsAsScriptError(t *testing.T) {
	site := &accessSite{myself: 401}
	built, _ := buildAccess(t, site)
	px := built.Proxies[jira.ProxyName]
	_, err := prepare(px, "POST", "/rest/api/3/search/jql")
	require.ErrorIs(t, err, cp.ErrScript)
	require.NotErrorIs(t, err, cp.ErrRefused)
	require.ErrorIs(t, err, core.ErrUnauthorized)

	// other routes are not checked
	before := site.count("GET /rest/api/3/myself")
	req, err := prepare(px, "GET", "/rest/api/3/issue/PROJ-1")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Equal(t, before, site.count("GET /rest/api/3/myself"))
}
