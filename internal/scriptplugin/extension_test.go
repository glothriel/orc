package scriptplugin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/expr"
	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

// goClient is a script client of a Go plugin: it adds a token and points the
// request at base.
type goClient struct{ base *url.URL }

func (c goClient) Prepare(_ context.Context, _ string, _ core.SandboxAccess, req *http.Request) error {
	req.Header.Set("Authorization", "token t0k")
	cp.Target(c.base, req)
	return nil
}

const extJS = `
export const eventTypes = { assigned: { summary: "Assigned" } };
export const nodes = {
  list: {
    params: { type: "object", additionalProperties: false, properties: { q: { type: "string", default: "x" } } },
    ports: ["found"],
    async run(cfg, params, { fetch }) {
      const r = await fetch("gh", "/search?q=" + params.q);
      return { port: "found", output: { auth: r.json().auth, cfg: Object.keys(cfg).length, frozen: Object.isFrozen(cfg), secret: typeof secret } };
    },
  },
};
export const poll = {
  interval: "30s",
  async run(cfg, cursor, { fetch }) {
    const r = await fetch("gh", "/search");
    if (r.status !== 200) throw new Error("down");
    return { entities: [{ kind: "issue", id: "1", data: { n: 1 } }], cursor: (cursor || 0) + 1 };
  },
};
export function diff(prev, cur) { return [{ type: "assigned", subject: "gh:1", data: {} }]; }
export async function fetch(cfg, ref, { fetch }) { return { data: { n: 2 } }; }
export function hook(cfg, { headers, body, webhookSecret, hmacSha256, secret }) {
  if (typeof secret !== "undefined") return { status: 500, message: "secret" };
  if (hmacSha256(webhookSecret(), body) !== headers["x-sig"]) return { status: 401 };
  return { entities: [{ kind: "issue", id: "7" }] };
}
`

const hookOnlyJS = `
export const eventTypes = { pinged: {} };
export function hook(cfg, { webhookSecret, body }) {
  return { events: [{ type: "pinged", subject: "gh:" + webhookSecret(), data: {} }] };
}
`

func extServer(t *testing.T, status *int) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *status != 200 {
			w.WriteHeader(*status)
		}
		_, _ = w.Write([]byte(`{"auth":"` + r.Header.Get("Authorization") + `"}`))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u
}

func extDeps(t *testing.T) plugin.PluginDeps {
	t.Helper()
	t.Setenv("WH", "s3cret")
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}
}

func buildExt(t *testing.T, base *url.URL, hookSecret string, scripts map[string]string) []plugin.Extension {
	t.Helper()
	built := plugin.Contribution{
		ScriptClients: map[string]cp.Proxy{"gh": goClient{base: base}},
		HookSecret:    hookSecret,
	}
	exts, err := BuildExtensions("gh", extDeps(t), built, scripts)
	require.NoError(t, err)
	return exts
}

func TestExtensionLoadErrors(t *testing.T) {
	for name, tc := range map[string]struct{ key, src, msg string }{
		"proxies":   {"a", `export const proxies = {x: {url: () => "http://x"}};`, `unknown export "proxies"`},
		"schema":    {"a", `export const configSchema = {type: "object"};`, `unknown export "configSchema"`},
		"unknown":   {"a", `export const other = 1;`, `unknown export "other"`},
		"syntax":    {"a", `export const = ;`, "plugins.gh.scripts.a"},
		"badkey":    {"A_", `export const nodes = {};`, "plugins.gh.scripts.A_"},
		"nodiff":    {"a", `export const poll = {interval: "30s", run() {}};`, `needs the export "diff"`},
		"diffalone": {"a", `export function diff() {}`, `needs the export "poll"`},
		"hookpoll":  {"a", `export const poll = {interval: "30s", run() {}}; export function diff() {} export function hook() {}`, `need the export "fetch"`},
		"shortpoll": {"a", `export const poll = {interval: "1s", run() {}}; export function diff() {}`, "minimum"},
		"badnode":   {"a", `export const nodes = {x: {params: {type: "object"}}};`, "nodes.x.run"},
	} {
		t.Run(name, func(t *testing.T) {
			scripts := map[string]string{tc.key: tc.src}
			_, err := OfflineExtensions("gh", scripts)
			require.ErrorContains(t, err, tc.msg)
			require.ErrorContains(t, err, "plugins.gh.scripts."+tc.key)
			_, err = BuildExtensions("gh", plugin.PluginDeps{}, plugin.Contribution{}, scripts)
			require.ErrorContains(t, err, tc.msg)
		})
	}
}

func TestOfflineExtensions(t *testing.T) {
	c, err := OfflineExtensions("gh", map[string]string{"one": extJS, "two": hookOnlyJS})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"gh.assigned", "gh.pinged"}, c.EventTypes)
	require.Len(t, c.NodeTypes, 1)
	require.Contains(t, c.NodeTypes, "gh.list")
	require.Equal(t, []string{"found"}, c.NodeTypes["gh.list"].Ports(core.NodeSpec{}))
	require.Len(t, c.Definitions.Events, 2)
	require.Len(t, c.Definitions.Nodes, 1)
	require.Contains(t, c.Definitions.Nodes[0].Summary, "extension gh.one")
	require.Empty(t, c.Definitions.Configs)

	// a node of an offline contribution never runs
	_, err = c.NodeTypes["gh.list"].Execute(context.Background(), core.ExecContext{}, core.NodeSpec{ID: "n"})
	require.Error(t, err)

	empty, err := OfflineExtensions("gh", nil)
	require.NoError(t, err)
	require.Empty(t, empty.NodeTypes)
}

func TestOfflineExtensionsClash(t *testing.T) {
	_, err := OfflineExtensions("gh", map[string]string{"one": extJS, "two": extJS})
	require.ErrorContains(t, err, "plugins.gh.scripts.two")
	require.ErrorContains(t, err, "plugins.gh.scripts.one")
}

func TestExtensionNodeFetchAndReadOnlyConfig(t *testing.T) {
	status := 200
	exts := buildExt(t, extServer(t, &status), "env:WH", map[string]string{"one": extJS})
	require.Len(t, exts, 1)
	e := exts[0]
	require.Equal(t, "one", e.Key)
	require.Equal(t, 30*time.Second, e.PollInterval)
	require.Equal(t, []string{"gh.assigned"}, e.EventTypes)

	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	out, err := e.NodeTypes["gh.list"].Execute(context.Background(), x, core.NodeSpec{ID: "n", Type: "gh.list", Attrs: map[string]any{"q": "a"}})
	require.NoError(t, err)
	require.Equal(t, "found", out.Port)
	require.Equal(t, map[string]any{"auth": "token t0k", "cfg": 0.0, "frozen": true, "secret": "undefined"}, out.Output)
}

func TestExtensionRefusesProxyName(t *testing.T) {
	status := 200
	src := `export const nodes = {p: {params: {type: "object"}, async run(cfg, params, {fetch}) { await fetch("anthropic", "/x"); return {}; }}};`
	exts := buildExt(t, extServer(t, &status), "", map[string]string{"k": src})
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	_, err := exts[0].NodeTypes["gh.p"].Execute(context.Background(), x, core.NodeSpec{ID: "n", Type: "gh.p", Attrs: map[string]any{}})
	require.ErrorContains(t, err, `"anthropic" is not a script client of the plugin "gh"`)
}

func TestExtensionPollSourceAndCursor(t *testing.T) {
	status := 200
	exts := buildExt(t, extServer(t, &status), "", map[string]string{"one": extJS})
	e := exts[0]
	ctx := context.Background()
	refs, cur, err := e.Source.Changed(ctx, core.PollCursor{Name: "poll:gh.one"})
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "gh.one", Kind: "issue", ID: "1"}}, refs)
	snap, err := e.Source.Fetch(ctx, refs[0])
	require.NoError(t, err)
	require.Equal(t, "gh.one", snap.Ref.Source)
	evs, err := e.Differ.Diff(nil, snap)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "gh.assigned", evs[0].Type)
	require.True(t, strings.HasPrefix(evs[0].DedupeKey, "gh.one:"))

	// a failing poll returns the error and the poller's cursor, and the
	// script's own cursor stays
	status = 500
	_, back, err := e.Source.Changed(ctx, cur)
	require.ErrorContains(t, err, "down")
	require.Equal(t, cur, back)
	status = 200
	src := e.Source.(*scriptSource)
	require.EqualValues(t, 1, src.cursor)
	_, _, err = e.Source.Changed(ctx, cur)
	require.NoError(t, err)
	require.EqualValues(t, 2, src.cursor)
}

func hookRequest(t *testing.T, h core.EventHook, body, sig string) core.HookResult {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/hooks/gh.one", strings.NewReader(body))
	if sig != "" {
		r.Header.Set("X-Sig", sig)
	}
	return h.ServeHook(httptest.NewRecorder(), r, "")
}

func TestExtensionHookSecret(t *testing.T) {
	status := 200
	base := extServer(t, &status)

	exts := buildExt(t, base, "env:WH", map[string]string{"two": hookOnlyJS})
	res := hookRequest(t, exts[0].Hook, "{}", "")
	require.Zero(t, res.Status)
	require.Equal(t, "gh:s3cret", res.Events[0].Subject)
	require.Equal(t, "gh.pinged", res.Events[0].Type)

	// with a poll, the source's webhook verifies with hmacSha256
	exts = buildExt(t, base, "env:WH", map[string]string{"one": extJS})
	src := exts[0].Source
	_, err := src.Webhook(context.Background(), map[string][]string{"X-Sig": {"bad"}}, []byte("{}"))
	require.ErrorIs(t, err, core.ErrUnauthorized)
	sig := hmacHex("s3cret", "{}")
	refs, err := src.Webhook(context.Background(), map[string][]string{"X-Sig": {sig}}, []byte("{}"))
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "gh.one", Kind: "issue", ID: "7"}}, refs)
}

func hmacHex(key, data string) string { return hmacSha256Hex(key, data) }

func TestExtensionHookWithoutSecretAnswers401(t *testing.T) {
	status := 200
	base := extServer(t, &status)
	ran := `export function hook() { globalThis.ran = true; return {}; }`
	exts := buildExt(t, base, "", map[string]string{"a": ran, "b": extJS})
	res := hookRequest(t, exts[0].Hook, "{}", "")
	require.Equal(t, http.StatusUnauthorized, res.Status)
	_, err := exts[1].Source.Webhook(context.Background(), nil, []byte("{}"))
	require.ErrorIs(t, err, core.ErrUnauthorized)
}

func TestScriptPluginConfigSchemaRejectsScripts(t *testing.T) {
	src := `export const configSchema = {type: "object", properties: {scripts: {type: "object"}}};`
	_, err := Load(writeDir(t, map[string]string{"x.js": src}))
	require.ErrorContains(t, err, `declares "scripts"`)
}

func hmacSha256Hex(key, data string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil))
}
