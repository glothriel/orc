package cp_test

import (
	"context"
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

// pkt is a pkt-line.
func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

const (
	zero = "0000000000000000000000000000000000000000"
	oid  = "1111111111111111111111111111111111111111"
)

func TestEgressUnknownProxy(t *testing.T) {
	e := cp.NewEgress(map[string]cp.Upstream{}, nil, nil)
	code, body := call(t, e, "nope", "GET", "/x", "", nil)
	require.Equal(t, http.StatusNotFound, code)
	require.Contains(t, body, `no service "nope"`)
}

func TestEgressUpstreamDown(t *testing.T) {
	e := cp.NewEgress(map[string]cp.Upstream{
		"x": scriptProxyAt(t, "x", `req.headers["X-Api-Key"] = "k";`, nil, &url.URL{Scheme: "http", Host: "127.0.0.1:1"}),
	}, nil, nil)
	code, body := call(t, e, "x", "GET", "/v1", "", nil)
	require.Equal(t, http.StatusBadGateway, code)
	require.Contains(t, body, "upstream failed")
}

func TestRegistryRejectsUnknownProxy(t *testing.T) {
	r := cp.NewRegistry(cp.RegistryDeps{})
	r.SetProxies([]string{"anthropic", "git"})
	err := r.Connected(context.Background(), core.EdgeInfo{ID: "e1", Proxies: []string{"git", "gitlab"}})
	require.ErrorContains(t, err, `proxy "gitlab" is not configured on the control plane`)
}
