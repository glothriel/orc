package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

type cfgDecoder struct{ cfg PluginConfig }

func (d cfgDecoder) Decode(v any) error { *(v.(*PluginConfig)) = d.cfg; return nil }

func now() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) }

func newHook(t *testing.T, c PluginConfig) *hook {
	t.Helper()
	deps := plugin.PluginDeps{Clock: sysmem.NewClock(now()), Secrets: secret.NewResolver(sysmem.NewClock(now()))}
	built, err := Plugin().Build(deps, cfgDecoder{c})
	require.NoError(t, err)
	return built.Hook.(*hook)
}

func serve(h *hook, method, name, body string, header map[string]string) (core.HookResult, *httptest.ResponseRecorder) {
	r := httptest.NewRequest(method, "/hooks/webhook/"+name, strings.NewReader(body))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	return h.ServeHook(w, r, name), w
}

func TestStatusTable(t *testing.T) {
	h := newHook(t, PluginConfig{Endpoints: []string{"form"}, MaxBody: "16"})
	for _, tc := range []struct {
		name, method, ep, body string
		hdr                    map[string]string
		status                 int
	}{
		{"ok", "POST", "form", `{"a":1}`, nil, 0},
		{"text/plain", "POST", "form", `{"a":1}`, map[string]string{"Content-Type": "text/plain"}, 0},
		{"unknown", "POST", "nope", `{}`, nil, 404},
		{"too big", "POST", "form", `{"a":"0123456789abcdef"}`, nil, 413},
		{"invalid json", "POST", "form", `{`, nil, 400},
		{"array", "POST", "form", `[1]`, nil, 400},
		{"null", "POST", "form", `null`, nil, 400},
		{"get", "GET", "form", ``, nil, 405},
		{"long key", "POST", "form", `{}`, map[string]string{"Idempotency-Key": strings.Repeat("k", 256)}, 400},
		{"max key", "POST", "form", `{}`, map[string]string{"Idempotency-Key": strings.Repeat("k", 255)}, 0},
		{"options", "OPTIONS", "form", ``, nil, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _ := serve(h, tc.method, tc.ep, tc.body, tc.hdr)
			require.Equal(t, tc.status, res.Status, res.Message)
			if tc.status != 0 {
				require.Empty(t, res.Events)
			}
		})
	}
}

func TestEventAndDedupe(t *testing.T) {
	h := newHook(t, PluginConfig{Endpoints: []string{"form", "other"}})
	res, _ := serve(h, "POST", "form", `{"token":"t1","endpoint":"spoof"}`, nil)
	require.Len(t, res.Events, 1)
	ev := res.Events[0]
	require.Equal(t, "webhook.received", ev.Type)
	require.Equal(t, "webhook:form", ev.Subject)
	require.Equal(t, map[string]any{"token": "t1", "endpoint": "form"}, ev.Data)
	require.Equal(t, core.Actor{}, ev.Actor)
	require.Equal(t, now(), ev.At)
	sum := sha256.Sum256([]byte(`{"token":"t1","endpoint":"spoof"}`))
	require.Equal(t, "webhook:form:"+hex.EncodeToString(sum[:]), ev.DedupeKey)

	res, _ = serve(h, "POST", "form", `{}`, map[string]string{"Idempotency-Key": "abc"})
	require.Equal(t, "webhook:form:abc", res.Events[0].DedupeKey)
	res, _ = serve(h, "POST", "other", `{}`, map[string]string{"Idempotency-Key": "abc"})
	require.Equal(t, "webhook:other:abc", res.Events[0].DedupeKey)
}

func TestCORS(t *testing.T) {
	h := newHook(t, PluginConfig{Endpoints: []string{"form"}, CORSOrigins: []string{"https://a.example"}})
	listed := map[string]string{"Origin": "https://a.example"}
	_, w := serve(h, "OPTIONS", "form", "", listed)
	require.Equal(t, "https://a.example", w.Header().Get("Access-Control-Allow-Origin"))
	require.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "POST")
	require.Contains(t, w.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key")
	_, w = serve(h, "POST", "form", `{}`, listed)
	require.Equal(t, "https://a.example", w.Header().Get("Access-Control-Allow-Origin"))
	_, w = serve(h, "POST", "form", `[`, listed)
	require.Equal(t, "https://a.example", w.Header().Get("Access-Control-Allow-Origin"), "error answers too")
	_, w = serve(h, "POST", "nope", `{}`, listed)
	require.Equal(t, "https://a.example", w.Header().Get("Access-Control-Allow-Origin"))
	_, w = serve(h, "OPTIONS", "form", "", map[string]string{"Origin": "https://evil.example"})
	require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, w.Header().Get("Access-Control-Allow-Methods"))

	plain := newHook(t, PluginConfig{Endpoints: []string{"form"}})
	_, w = serve(plain, "POST", "form", `{}`, listed)
	require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, w.Header().Get("Vary"))
}

func TestSignature(t *testing.T) {
	t.Setenv("WH_SECRET", "s3cret")
	h := newHook(t, PluginConfig{Endpoints: []string{"signed", "open"}, Secrets: map[string]string{"signed": "env:WH_SECRET"}})
	body := `{"a":1}`
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(body))
	good := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	for name, sig := range map[string]string{"missing": "", "wrong": "sha256=" + strings.Repeat("0", 64), "no prefix": strings.TrimPrefix(good, "sha256="), "not hex": "sha256=zz"} {
		res, _ := serve(h, "POST", "signed", body, map[string]string{"X-Orc-Signature": sig})
		require.Equal(t, 401, res.Status, name)
	}
	res, _ := serve(h, "POST", "signed", body, map[string]string{"X-Orc-Signature": good})
	require.Equal(t, 0, res.Status)
	require.Len(t, res.Events, 1)
	res, _ = serve(h, "POST", "open", body, nil)
	require.Equal(t, 0, res.Status, "an endpoint without a secret is open")

	t.Setenv("WH_SECRET", "rotated")
	res, _ = serve(h, "POST", "signed", body, map[string]string{"X-Orc-Signature": good})
	require.Equal(t, 401, res.Status, "the secret is resolved at use")
	t.Setenv("WH_SECRET", "")
	res, _ = serve(h, "POST", "signed", body, map[string]string{"X-Orc-Signature": good})
	require.Equal(t, 500, res.Status)
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker(nil, nil)
	for name, tc := range map[string]struct {
		cfg PluginConfig
		err string
	}{
		"empty":       {PluginConfig{Endpoints: []string{""}}, "empty"},
		"not safe":    {PluginConfig{Endpoints: []string{"a/b"}}, "not URL-safe"},
		"duplicate":   {PluginConfig{Endpoints: []string{"a", "a"}}, "twice"},
		"max_body":    {PluginConfig{Endpoints: []string{"a"}, MaxBody: "lots"}, "max_body"},
		"max_body 0":  {PluginConfig{Endpoints: []string{"a"}, MaxBody: "0"}, "max_body"},
		"origin path": {PluginConfig{Endpoints: []string{"a"}, CORSOrigins: []string{"https://x.example/p"}}, "not an origin"},
		"origin bare": {PluginConfig{Endpoints: []string{"a"}, CORSOrigins: []string{"x.example"}}, "not an origin"},
		"origin *":    {PluginConfig{Endpoints: []string{"a"}, CORSOrigins: []string{"*"}}, "not an origin"},
		"secret key":  {PluginConfig{Endpoints: []string{"a"}, Secrets: map[string]string{"b": "env:X"}}, "not in endpoints"},
		"secret ref":  {PluginConfig{Endpoints: []string{"a"}, Secrets: map[string]string{"a": "plain"}}, "secrets.a"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Plugin().Check(cfgDecoder{tc.cfg}, refs)
			require.ErrorContains(t, err, tc.err)
		})
	}
	require.NoError(t, Plugin().Check(cfgDecoder{PluginConfig{
		Endpoints: []string{"a", "b-1", "c_2", "d.3"}, MaxBody: "1MiB",
		CORSOrigins: []string{"https://x.example", "http://localhost:5173"},
		Secrets:     map[string]string{"a": "env:X"},
	}}, refs))
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"1024": 1024, "256KiB": 256 << 10, "2MiB": 2 << 20} {
		got, err := parseSize(in)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "-1", "0", "1GiB", "KiB", "1.5MiB"} {
		_, err := parseSize(in)
		require.Error(t, err, in)
	}
}

func TestPluginContract(t *testing.T) {
	cfg := cfgDecoder{PluginConfig{Endpoints: []string{"form"}}}
	built, err := Plugin().Build(plugin.PluginDeps{Clock: sysmem.NewClock(now())}, cfg)
	require.NoError(t, err)
	plugin.TestPluginWith(t, Plugin(), cfg, built)
}
