package cp_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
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
	return callAs(t, e, core.JobGrant{}, service, method, target, body, hdr)
}

func callAs(t *testing.T, e *cp.Egress, access core.JobGrant, service, method, target, body string, hdr map[string]string) (int, string) {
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
	e := cp.NewEgress(map[string]cp.Proxy{}, nil, nil)
	code, body := call(t, e, "nope", "GET", "/x", "", nil)
	require.Equal(t, http.StatusNotFound, code)
	require.Contains(t, body, `no proxy "nope"`)
}

func TestEgressUpstreamDown(t *testing.T) {
	e := cp.NewEgress(map[string]cp.Proxy{
		"x": scriptProxyAt(t, "x", `req.headers["X-Api-Key"] = "k";`, nil, &url.URL{Scheme: "http", Host: "127.0.0.1:1"}),
	}, nil, nil)
	code, body := call(t, e, "x", "GET", "/v1", "", nil)
	require.Equal(t, http.StatusBadGateway, code)
	require.Contains(t, body, "upstream failed")
}

func TestRegistryRejectsUnknownProxy(t *testing.T) {
	r := cp.NewRegistry(cp.RegistryDeps{})
	r.SetProxies([]string{"anthropic", "git"})
	err := r.Connected(context.Background(), core.WorkerInfo{ID: "e1", Proxies: []string{"git", "gitlab"}})
	require.ErrorContains(t, err, `proxy "gitlab" is not configured on the control plane`)
}

// retryProxy points at base; repeatable and limited drive the RetryProxy hooks.
type retryProxy struct {
	base       *url.URL
	repeatable bool
	limited    bool
}

func (p retryProxy) Prepare(_ context.Context, _ string, _ core.JobGrant, req *http.Request) error {
	cp.Target(p.base, req)
	return nil
}
func (p retryProxy) Repeatable(*http.Request) bool { return p.repeatable }
func (p retryProxy) RateLimited(r *http.Response) bool {
	return p.limited && r.StatusCode == http.StatusForbidden
}

// plainProxy is a Proxy without RetryProxy.
type plainProxy struct{ base *url.URL }

func (p plainProxy) Prepare(_ context.Context, _ string, _ core.JobGrant, req *http.Request) error {
	cp.Target(p.base, req)
	return nil
}

// flaky answers with the steps in order, the last one for every further
// request; a step is a status, or 0 for a reset connection.
func flaky(t *testing.T, retryAfter string, steps ...int) (*url.URL, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		i := int(n.Add(1)) - 1
		step := steps[min(i, len(steps)-1)]
		if step == 0 {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = c.Close()
			}
			return
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(step)
		_, _ = w.Write([]byte("up"))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u, &n
}

func egressOf(p cp.Proxy) *cp.Egress { return cp.NewEgress(map[string]cp.Proxy{"p": p}, nil, nil) }

func doEgress(t *testing.T, e *cp.Egress, method, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, "/x", strings.NewReader(body))
	resp, err := e.Egress(context.Background(), "e1", "p", core.JobGrant{}, req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestEgressRepeatsLostConnection(t *testing.T) {
	u, n := flaky(t, "", 0, 200)
	resp := doEgress(t, egressOf(plainProxy{u}), "POST", "payload")
	require.Equal(t, 200, resp.StatusCode)
	require.EqualValues(t, 2, n.Load())
}

func TestEgressRepeats5xxOnlyWhenRepeatable(t *testing.T) {
	u, n := flaky(t, "", 503, 200)
	require.Equal(t, 200, doEgress(t, egressOf(plainProxy{u}), "GET", "").StatusCode)
	require.EqualValues(t, 2, n.Load())

	u, n = flaky(t, "9", 503)
	resp := doEgress(t, egressOf(plainProxy{u}), "POST", "x")
	require.Equal(t, 503, resp.StatusCode)
	require.Equal(t, "9", resp.Header.Get("Retry-After"))
	require.EqualValues(t, 1, n.Load())
}

func TestEgressRetryProxySignal(t *testing.T) {
	// Non-repeatable upstream 503: 502 without Retry-After, one attempt.
	u, n := flaky(t, "5", 503)
	resp := doEgress(t, egressOf(retryProxy{base: u}), "POST", "x")
	require.Equal(t, 502, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Retry-After"))
	require.EqualValues(t, 1, n.Load())

	// Repeatable proxy request: retried, then 503 with Retry-After.
	u, n = flaky(t, "", 502)
	resp = doEgress(t, egressOf(retryProxy{base: u, repeatable: true}), "POST", "x")
	require.Equal(t, 503, resp.StatusCode)
	require.NotEmpty(t, resp.Header.Get("Retry-After"))
	require.EqualValues(t, 3, n.Load())

	// Lost connection that persists: 503.
	u, _ = flaky(t, "", 0)
	resp = doEgress(t, egressOf(retryProxy{base: u}), "POST", "x")
	require.Equal(t, 503, resp.StatusCode)
	require.NotEmpty(t, resp.Header.Get("Retry-After"))

	// Other statuses pass through.
	u, _ = flaky(t, "", 404)
	require.Equal(t, 404, doEgress(t, egressOf(retryProxy{base: u}), "POST", "x").StatusCode)
}

func TestEgress429RetryAfter(t *testing.T) {
	u, n := flaky(t, "0", 429, 200)
	require.Equal(t, 200, doEgress(t, egressOf(plainProxy{u}), "POST", "x").StatusCode)
	require.EqualValues(t, 2, n.Load())

	// Exhausted: a plain proxy passes it through, a RetryProxy signals 503.
	u, n = flaky(t, "0", 429)
	resp := doEgress(t, egressOf(plainProxy{u}), "POST", "x")
	require.Equal(t, 429, resp.StatusCode)
	require.Equal(t, "0", resp.Header.Get("Retry-After"))
	require.EqualValues(t, 3, n.Load())
	u, _ = flaky(t, "0", 429)
	require.Equal(t, 503, doEgress(t, egressOf(retryProxy{base: u}), "POST", "x").StatusCode)
}

func TestEgressRateLimitedByProxy(t *testing.T) {
	u, n := flaky(t, "0", 403, 200)
	resp := doEgress(t, egressOf(retryProxy{base: u, limited: true}), "POST", "x")
	require.Equal(t, 200, resp.StatusCode)
	require.EqualValues(t, 2, n.Load())
}

func TestEgressLargeBodyRepeated(t *testing.T) {
	var sizes []int
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sizes = append(sizes, len(b))
		require.EqualValues(t, len(b), r.ContentLength)
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("done"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	body := strings.Repeat("a", 2<<20)
	req := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	resp, err := egressOf(plainProxy{u}).Egress(context.Background(), "e1", "p", core.JobGrant{}, req)
	require.NoError(t, err)
	files, _ := os.ReadDir(tmp)
	require.Len(t, files, 1, "the body is spilled while the response is open")
	b, _ := io.ReadAll(resp.Body)
	require.Equal(t, "done", string(b))
	require.NoError(t, resp.Body.Close())
	files, _ = os.ReadDir(tmp)
	require.Empty(t, files)
	require.Equal(t, []int{2 << 20, 2 << 20}, sizes)
}

func TestEgressStopsOnCancelledContext(t *testing.T) {
	u, n := flaky(t, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("GET", "/x", nil)
	resp, err := egressOf(plainProxy{u}).Egress(ctx, "e1", "p", core.JobGrant{}, req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 502, resp.StatusCode)
	require.LessOrEqual(t, n.Load(), int32(1))
}

func TestEgressRefusesDotDotPaths(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Proxy{"x": scriptProxyAt(t, "x", `req.headers["X-Api-Key"] = "k";`, nil, base)}, nil, nil)
	for _, target := range []string{
		"/loki/api/v1/query/../../../../admin/secrets",
		"/a/%2e%2e/admin",
		"/a/%2E%2E/admin",
		"/a/..%2fadmin",
		"/a/%252e%252e/admin",
		"/a/..%5cadmin",
		"/a/..",
	} {
		code, body := call(t, e, "x", "GET", target, "", nil)
		require.Equal(t, http.StatusForbidden, code, target)
		require.Contains(t, body, ".. segment", target)
	}
	require.Empty(t, got)
	code, _ := call(t, e, "x", "GET", "/a/..b/c...d/%2e", "", nil)
	require.Equal(t, http.StatusOK, code)
}

type hostProxy struct{ host, reqHost *string }

func (p hostProxy) Prepare(_ context.Context, _ string, _ core.JobGrant, req *http.Request) error {
	*p.host, *p.reqHost = req.URL.Host, req.Host
	return fmt.Errorf("%w: seen", cp.ErrRefused)
}

func TestEgressSetsHostBeforePrepare(t *testing.T) {
	var host, reqHost string
	e := cp.NewEgress(map[string]cp.Proxy{"p": hostProxy{&host, &reqHost}}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "http://private.example.com/x", nil)
	req.Host = "spoofed"
	resp, err := e.Egress(context.Background(), "e1", "p", core.JobGrant{}, req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, "private.example.com", host)
	require.Equal(t, "private.example.com", reqHost)
}
