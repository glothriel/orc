package oci

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"orc/internal/plugin"
	"orc/internal/secret"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time)
	return ch
}
func (c *fakeClock) advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func TestPluginContract(t *testing.T) {
	built, err := Plugin().Build(plugin.PluginDeps{Clock: &fakeClock{}}, nopDecoder{})
	if err != nil {
		t.Fatal(err)
	}
	plugin.TestPlugin(t, Plugin(), built)
}

func TestPluginContractWatching(t *testing.T) {
	cfg := yamlDec{"registries:\n  r:\n    url: https://reg.example.com\n    username: env:U\n    password: env:P\n    watch:\n      - repository: team/app\npoll_interval: 30s\n"}
	deps := plugin.PluginDeps{Clock: &fakeClock{}, Secrets: secret.NewResolver(&fakeClock{})}
	built, err := Plugin().Build(deps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if built.Source == nil || built.Differ == nil || built.PollInterval != 30*time.Second {
		t.Errorf("source %v, differ %v, poll %v", built.Source, built.Differ, built.PollInterval)
	}
	plugin.TestPluginWith(t, Plugin(), cfg, built)
}

type nopDecoder struct{}

func (nopDecoder) Decode(any) error { return nil }

func TestScopeFor(t *testing.T) {
	for path, want := range map[string]string{
		"/v2/":                                "",
		"/v2":                                 "",
		"/v2/_catalog":                        "",
		"/v2/library/alpine/manifests/latest": "repository:library/alpine:pull",
		"/v2/a/b/c/blobs/sha256:abc":          "repository:a/b/c:pull",
		"/v2/busybox/tags/list":               "repository:busybox:pull",
	} {
		if got := scopeFor(path); got != want {
			t.Errorf("scopeFor(%q) = %q, want %q", path, got, want)
		}
	}
}

type realm struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
	last  *http.Request
	body  string
	code  int
}

func newRealm(body string) *realm {
	r := &realm{body: body, code: 200}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.calls++
		r.last = req
		code, b := r.code, r.body
		r.mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte(b))
	}))
	return r
}

func args(realmURL, path string) map[string]any {
	return map[string]any{"realm": realmURL, "service": "reg", "path": path, "username": "u", "password": "s3cret"}
}

func call(t *testing.T, tk *tokens, a map[string]any) (any, error) {
	t.Helper()
	return tk.Func()(context.Background(), []any{a})
}

func TestTokenRequestAndCache(t *testing.T) {
	r := newRealm(`{"token":"T1","expires_in":300}`)
	defer r.Close()
	clock := &fakeClock{t: time.Unix(1000, 0)}
	tk := newTokens(clock, nil)

	got, err := call(t, tk, args(r.URL, "/v2/lib/app/manifests/v1"))
	if err != nil || got != "T1" {
		t.Fatalf("got %v, %v", got, err)
	}
	u, p, ok := r.last.BasicAuth()
	if !ok || u != "u" || p != "s3cret" {
		t.Errorf("basic auth = %q %q %v", u, p, ok)
	}
	q := r.last.URL.Query()
	if q.Get("service") != "reg" || q.Get("scope") != "repository:lib/app:pull" {
		t.Errorf("query = %v", q)
	}

	_, _ = call(t, tk, args(r.URL, "/v2/lib/app/blobs/sha256:x")) // same scope: cached
	if r.calls != 1 {
		t.Errorf("calls = %d, want 1", r.calls)
	}
	_, _ = call(t, tk, args(r.URL, "/v2/other/manifests/v1")) // other scope
	if r.calls != 2 {
		t.Errorf("calls = %d, want 2", r.calls)
	}
	_, _ = call(t, tk, args(r.URL, "/v2/")) // no scope
	if r.calls != 3 || r.last.URL.Query().Has("scope") {
		t.Errorf("calls = %d, query %v", r.calls, r.last.URL.Query())
	}

	clock.advance(289 * time.Second) // within lifetime minus margin
	_, _ = call(t, tk, args(r.URL, "/v2/lib/app/manifests/v1"))
	if r.calls != 3 {
		t.Errorf("calls = %d, want 3 before expiry", r.calls)
	}
	clock.advance(2 * time.Second)
	_, _ = call(t, tk, args(r.URL, "/v2/lib/app/manifests/v1"))
	if r.calls != 4 {
		t.Errorf("calls = %d, want 4 after expiry", r.calls)
	}
}

func TestConcurrentFetchesShareOne(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		_, _ = w.Write([]byte(`{"token":"T","expires_in":300}`))
	}))
	defer srv.Close()
	tk := newTokens(&fakeClock{t: time.Unix(1000, 0)}, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := call(t, tk, args(srv.URL, "/v2/lib/app/blobs/sha256:x"))
			if err != nil || got != "T" {
				t.Errorf("got %v, %v", got, err)
			}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestAccessTokenAndDefaultLifetime(t *testing.T) {
	r := newRealm(`{"access_token":"A"}`)
	defer r.Close()
	clock := &fakeClock{t: time.Unix(1000, 0)}
	tk := newTokens(clock, nil)
	if got, err := call(t, tk, args(r.URL, "/v2/")); err != nil || got != "A" {
		t.Fatalf("got %v, %v", got, err)
	}
	clock.advance(49 * time.Second)
	_, _ = call(t, tk, args(r.URL, "/v2/"))
	if r.calls != 1 {
		t.Errorf("calls = %d, want 1", r.calls)
	}
	clock.advance(2 * time.Second)
	_, _ = call(t, tk, args(r.URL, "/v2/"))
	if r.calls != 2 {
		t.Errorf("calls = %d, want 2", r.calls)
	}
}

func TestErrors(t *testing.T) {
	r := newRealm(`denied`)
	r.code = 401
	defer r.Close()
	tk := newTokens(&fakeClock{}, nil)

	_, err := call(t, tk, args(r.URL, "/v2/"))
	if err == nil || !strings.Contains(err.Error(), r.URL) || !strings.Contains(err.Error(), "401") {
		t.Errorf("non-200: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error leaks credentials: %v", err)
	}
	for _, k := range []string{"realm", "service", "path", "username", "password"} {
		a := args(r.URL, "/v2/")
		delete(a, k)
		if _, err := call(t, tk, a); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("missing %s: %v", k, err)
		}
	}
	if _, err := tk.Func()(context.Background(), nil); err == nil {
		t.Error("no argument: want error")
	}
	r.code, r.body = 200, `{}`
	if _, err := call(t, tk, args(r.URL, "/v2/")); err == nil {
		t.Error("empty token: want error")
	}
}

func TestCheckWatch(t *testing.T) {
	reg := func(extra string) string {
		return "registries:\n  a:\n    url: https://a.io\n    username: env:U\n    password: env:P\n" + extra
	}
	refs := secret.NewChecker(nil, nil)
	for name, tc := range map[string]struct{ cfg, bad string }{
		"ok":              {reg("    watch:\n      - repository: team/app\n        tags: ['v*', '1.?']\n      - repository: lib/chart\n") + "poll_interval: 30s\n", ""},
		"empty repo":      {reg("    watch:\n      - tags: ['v*']\n"), "not a repository name"},
		"invalid repo":    {reg("    watch:\n      - repository: Team/App\n"), "not a repository name"},
		"bad glob":        {reg("    watch:\n      - repository: x\n        tags: ['[']\n"), "not a glob"},
		"repeated repo":   {reg("    watch:\n      - repository: x\n      - repository: x\n"), "listed twice"},
		"bad interval":    {reg("") + "poll_interval: soon\n", "plugins.oci.poll_interval"},
		"neg interval":    {reg("") + "poll_interval: -1s\n", "plugins.oci.poll_interval"},
		"worker watch":    {"registries: [a]\nwatch: []\n", "watch"},
		"worker entries":  {"registries:\n  - repository: x\n", "registries"},
		"worker interval": {"registries: [a]\npoll_interval: 10s\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := Plugin().Check(yamlDec{tc.cfg}, refs)
			if tc.bad == "" && err != nil || tc.bad != "" && (err == nil || !strings.Contains(err.Error(), tc.bad)) {
				t.Errorf("err = %v, want %q", err, tc.bad)
			}
		})
	}
}
