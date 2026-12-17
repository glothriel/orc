package scriptplugin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/script"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

const probeJS = `
export const configSchema = {
  type: "object", additionalProperties: false, required: ["url", "api_key"],
  properties: {
    url: { type: "string" },
    api_key: { type: "string", format: "ref" },
    webhook_secret: { type: "string", format: "ref" },
  },
};
export const eventTypes = { alert: { summary: "x" } };
export const proxies = {
  probe: {
    url: (cfg) => cfg.url,
    prepare(cfg, { req, secret, refuse }) {
      if (req.method !== "GET") refuse("read only");
      if (req.path === "/other") secret("env:ORC_T_OTHER");
      if (req.path === "/boom") throw new Error("boom");
      delete req.headers["x-drop"];
      req.headers["Authorization"] = "Bearer " + secret(cfg.api_key);
    },
  },
};
export function hook(cfg, { headers, body, secret, hmacSha256 }) {
  if (hmacSha256(secret(cfg.webhook_secret), body) !== headers["x-signature"]) {
    return { status: 401, message: "bad signature" };
  }
  const a = JSON.parse(body);
  if (a.mode === "none") return { status: 204 };
  if (a.mode === "bad") return { status: 400, message: "nope", events: [{ type: "alert", subject: "probe:x" }] };
  if (a.mode === "throw") throw new Error("boom");
  if (a.mode === "undeclared") return { events: [{ type: "nope", subject: "probe:x" }] };
  return { events: [{ type: "alert", subject: "probe:" + a.svc, data: { svc: a.svc } }] };
}
`

func buildProbe(t *testing.T, upstream string) plugin.Contribution {
	t.Helper()
	t.Setenv("ORC_T_KEY", "k1")
	t.Setenv("ORC_T_HOOK", "hs")
	t.Setenv("ORC_T_OTHER", "o")
	ps, err := Load(writeDir(t, map[string]string{"probe.js": probeJS}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{
		"url": upstream, "api_key": "env:ORC_T_KEY", "webhook_secret": "env:ORC_T_HOOK",
	})
	require.NoError(t, err)
	return c
}

func TestProxyPreparesAndRefuses(t *testing.T) {
	c := buildProbe(t, "http://up.example/base")
	px := c.Proxies["probe"]
	require.NotNil(t, px)

	req, _ := http.NewRequest(http.MethodGet, "http://sandbox/v1/q?a=1", nil)
	req.Header.Set("X-Drop", "1")
	req.Header.Set("X-Keep", "2")
	require.NoError(t, px.Prepare(context.Background(), "w", core.SandboxAccess{}, req))
	require.Equal(t, "http://up.example/base/v1/q?a=1", req.URL.String())
	require.Equal(t, "up.example", req.Host)
	require.Equal(t, "Bearer k1", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("X-Drop"))
	require.Equal(t, "2", req.Header.Get("X-Keep"))

	req, _ = http.NewRequest(http.MethodPost, "http://sandbox/v1/q", nil)
	err := px.Prepare(context.Background(), "w", core.SandboxAccess{}, req)
	require.ErrorIs(t, err, cp.ErrRefused)
	require.Contains(t, err.Error(), "read only")

	// a secret outside the plugin's config is not resolved
	req, _ = http.NewRequest(http.MethodGet, "http://sandbox/other", nil)
	err = px.Prepare(context.Background(), "w", core.SandboxAccess{}, req)
	require.ErrorIs(t, err, cp.ErrScript)
	require.Contains(t, err.Error(), "not a ref of plugins.probe")

	req, _ = http.NewRequest(http.MethodGet, "http://sandbox/boom", nil)
	require.ErrorIs(t, px.Prepare(context.Background(), "w", core.SandboxAccess{}, req), cp.ErrScript)
}

func TestProxyThroughEgress(t *testing.T) {
	var gotAuth, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	c := buildProbe(t, up.URL)
	eg := cp.NewEgress(c.Proxies, nil, nil)
	req, _ := http.NewRequest(http.MethodGet, "http://sandbox/v1/x", nil)
	resp, err := eg.Egress(context.Background(), "w", "probe", core.SandboxAccess{}, req)
	require.NoError(t, err)
	require.Equal(t, 200, resp.StatusCode)
	require.Equal(t, "Bearer k1", gotAuth)
	require.Equal(t, "/v1/x", gotPath)

	req, _ = http.NewRequest(http.MethodDelete, "http://sandbox/v1/x", nil)
	resp, err = eg.Egress(context.Background(), "w", "probe", core.SandboxAccess{}, req)
	require.NoError(t, err)
	require.Equal(t, 403, resp.StatusCode)
}

func sign(t *testing.T, _ plugin.Contribution, body string) string {
	t.Helper()
	m := hmac.New(sha256.New, []byte("hs"))
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

func serve(t *testing.T, c plugin.Contribution, body, sig string) core.HookResult {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/hooks/probe", strings.NewReader(body))
	r.Header.Set("X-Signature", sig)
	return c.Hook.ServeHook(httptest.NewRecorder(), r, "")
}

func TestHook(t *testing.T) {
	c := buildProbe(t, "http://up.example")
	require.NotNil(t, c.Hook)

	body := `{"svc":"api"}`
	res := serve(t, c, body, sign(t, c, body))
	require.Zero(t, res.Status)
	require.Len(t, res.Events, 1)
	require.Equal(t, "probe.alert", res.Events[0].Type)
	require.Equal(t, "probe:api", res.Events[0].Subject)
	require.Equal(t, map[string]any{"svc": "api"}, res.Events[0].Data)
	require.NotEmpty(t, res.Events[0].DedupeKey)

	res = serve(t, c, body, "wrong")
	require.Equal(t, 401, res.Status)
	require.Equal(t, "bad signature", res.Message)

	body = `{"mode":"none"}`
	require.Equal(t, 204, serve(t, c, body, sign(t, c, body)).Status)

	body = `{"mode":"bad"}`
	res = serve(t, c, body, sign(t, c, body))
	require.Equal(t, 400, res.Status)
	require.Equal(t, "nope", res.Message)
	require.Empty(t, res.Events)

	body = `{"mode":"throw"}`
	res = serve(t, c, body, sign(t, c, body))
	require.Equal(t, 500, res.Status)
	require.Empty(t, res.Events)
}

func TestFetchAnyStatusAndTransportError(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Thing", "v")
		if r.URL.Path == "/bad" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte("not json"))
			return
		}
		_, _ = w.Write([]byte(`{"a":[1,2]}`))
	}))
	c := buildProbe(t, up.URL)
	px := c.Proxies["probe"].(*scriptProxy)
	h := px.h
	h.proxies = c.Proxies

	r, err := h.fetch(context.Background(), nil, "probe", "/ok", nil)
	require.NoError(t, err)
	require.Equal(t, 200, r.status)
	require.Equal(t, "v", r.headers["x-thing"])
	require.Equal(t, `{"a":[1,2]}`, r.body)

	r, err = h.fetch(context.Background(), nil, "probe", "/bad", nil)
	require.NoError(t, err)
	require.Equal(t, 404, r.status)

	_, err = h.fetch(context.Background(), nil, "other", "/ok", nil)
	require.ErrorContains(t, err, "not a proxy of the plugin")

	// the script's view: json(), text(), headers, a rejection
	m, err := script.LoadModule("t.js", `
export async function view(cfg, fetch) {
  const ok = await fetch("probe", "/ok");
  const bad = await fetch("probe", "/bad");
  let jsonError = "";
  try { bad.json(); } catch (e) { jsonError = "thrown"; }
  let rejected = "";
  try { await fetch("nope", "/ok"); } catch (e) { rejected = "thrown"; }
  return { status: bad.status, a: ok.json().a, text: bad.text(), header: ok.headers["x-thing"], jsonError, rejected };
}`)
	require.NoError(t, err)
	h2 := &host{p: &scriptPlugin{name: "probe", module: m}, conf: map[string]any{}, client: h.client, proxies: h.proxies}
	v, _, err := h2.invoke(context.Background(), "view", nil, func(e *env) []any { return []any{e.fetchFn()} })
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"status": int64(404), "a": []any{int64(1), int64(2)}, "text": "not json", "header": "v",
		"jsonError": "thrown", "rejected": "thrown",
	}, v)

	up.Close()
	_, err = h.fetch(context.Background(), nil, "probe", "/ok", nil)
	require.Error(t, err)
}

func TestHookUndeclaredEventIs500ThroughRegistry(t *testing.T) {
	c := buildProbe(t, "http://up.example")
	checked, err := plugin.Check("probe", c)
	require.NoError(t, err)
	body := `{"mode":"undeclared"}`
	res := serve(t, checked, body, sign(t, checked, body))
	require.Equal(t, 500, res.Status)
	require.Empty(t, res.Events)

	body = `{"svc":"api"}`
	res = serve(t, checked, body, sign(t, checked, body))
	require.Len(t, res.Events, 1)
}

func TestPluginContractWithBuilt(t *testing.T) {
	c := buildProbe(t, "http://up.example")
	ps, err := Load(writeDir(t, map[string]string{"probe.js": probeJS}))
	require.NoError(t, err)
	plugin.TestPluginWith(t, ps[0], mapDecoder{"url": "http://up.example", "api_key": "env:ORC_T_KEY"}, c)
}

func TestFetchRefusesDotDotPaths(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer up.Close()
	c := buildProbe(t, up.URL)
	h := c.Proxies["probe"].(*scriptProxy).h
	h.proxies = c.Proxies
	for _, path := range []string{"/loki/query/../../admin", "/a/%2e%2e/admin", "/a/..%2fadmin", "/a/.."} {
		_, err := h.fetch(context.Background(), nil, "probe", path, nil)
		require.ErrorIs(t, err, cp.ErrRefused, path)
	}
	require.Zero(t, hits)
}
