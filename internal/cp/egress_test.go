package cp_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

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
		if strings.HasSuffix(r.URL.Path, "/redirect") {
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
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := e.Egress(context.Background(), "e1", service, req)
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

	code, _ = call(t, e, "git", http.MethodPost, "/acme/app.git/git-receive-pack", "pack", nil)
	require.Equal(t, http.StatusOK, code)
	<-got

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
