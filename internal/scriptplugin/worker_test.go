package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
)

const lokiWorker = `
export const configSchema = {
  type: "object", additionalProperties: false,
  properties: { max_lines: { type: "integer", default: 2 } },
};
export const tools = {
  logs: {
    params: { type: "object", additionalProperties: false, required: ["service"],
      properties: { service: { type: "string" } } },
    proxies: ["loki"],
    tools: (p, cfg) => [{
      name: "query_logs",
      description: "Logs of " + p.service,
      inputSchema: { type: "object", properties: { minutes: { type: "integer" } } },
      async call({ minutes = 5 }, { tunnel }) {
        const r = await tunnel.fetch("loki", "/q?svc=" + p.service + "&m=" + minutes);
        return r.json().lines.slice(-cfg.max_lines).join("\n") + "|" + r.status + "|" + r.headers["x-seen"];
      },
    }, {
      name: "other",
      description: "reads another proxy",
      async call(args, { tunnel }) { return (await tunnel.fetch("github", "/x")).text(); },
    }],
  },
};
export const sandboxProxies = { loki: { hosts: ["loki.example.com"], env: (url, token) => ({ LOKI_ADDR: url, LOKI_TOKEN: token }) } };
export const pluginSetup = (granted) => {
  if (granted.loki && granted.loki.mode === "null") { return null; }
  if (granted.loki && granted.loki.mode === "bad") { return "x"; }
  if (granted.loki && granted.loki.mode === "mixed") { return ["a", 1]; }
  return ["loki login " + (granted.loki ? granted.loki.org : "none")];
};
`

// fakeClient is a core.CPClient that answers PluginBundles from files.
type fakeClient struct {
	core.CPClient
	files map[string]string
	err   error
	calls []map[string]string
}

func (f *fakeClient) PluginBundles(_ context.Context, have map[string]string) ([]core.PluginBundle, error) {
	f.calls = append(f.calls, have)
	if f.err != nil {
		return nil, f.err
	}
	var out []core.PluginBundle
	for name, h := range have {
		src, ok := f.files[name]
		switch {
		case !ok:
			out = append(out, core.PluginBundle{Name: name, Error: "no worker file"})
		case sum(src) != h:
			out = append(out, core.PluginBundle{Name: name, Source: src, SHA256: sum(src)})
		}
	}
	return out, nil
}

type fakeTunnel struct {
	reqs []*http.Request
	acc  []core.JobGrant
}

func (f *fakeTunnel) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	tc, _ := core.ToolCallFrom(ctx)
	return f.RoundTrip(ctx, proxy, core.JobGrant{Job: tc.Job, Tool: tc.Tool}, req)
}

func (f *fakeTunnel) RoundTrip(_ context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	f.acc = append(f.acc, access)
	if proxy != "loki" {
		return nil, errors.New("unreachable")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"X-Seen": {"yes"}}, Body: io.NopCloser(strings.NewReader(`{"lines":["a","b","c"]}`))}, nil
}

func newSet(tunnel core.EgressTunnel, cfg map[string]any) *WorkerSet {
	return NewWorkerSet(tunnel, cfg, func(n string) bool { return n == "github" }, nil)
}

func TestWorkerSetSandboxProxyHosts(t *testing.T) {
	ctx := context.Background()
	set := newSet(&fakeTunnel{}, map[string]any{"loki": map[string]any{}})
	require.NoError(t, set.Sync(ctx, &fakeClient{files: map[string]string{"loki": lokiWorker}}))
	px := set.SandboxProxies()
	require.Len(t, px, 1)
	require.Equal(t, "loki", px[0].Name)
	require.Equal(t, []string{"loki.example.com"}, px[0].Hosts, "the loader prefixes names, never hosts")

	for name, hosts := range map[string]string{"wildcard": `["*.example.com"]`, "type": `"loki.example.com"`, "element": `[1]`} {
		t.Run(name, func(t *testing.T) {
			bad := strings.Replace(lokiWorker, `["loki.example.com"]`, hosts, 1)
			set := newSet(&fakeTunnel{}, map[string]any{"loki": map[string]any{}})
			require.NoError(t, set.Sync(ctx, &fakeClient{files: map[string]string{"loki": bad}}))
			require.Empty(t, set.SandboxProxies())
		})
	}
}

func TestWorkerSetSyncAndTool(t *testing.T) {
	ctx := context.Background()
	tun := &fakeTunnel{}
	set := newSet(tun, map[string]any{"loki": map[string]any{}, "github": map[string]any{}})
	client := &fakeClient{files: map[string]string{"loki": lokiWorker}}
	require.NoError(t, set.Sync(ctx, client))
	require.Equal(t, []map[string]string{{"loki": ""}}, client.calls, "a bundled plugin is not asked for")
	require.Equal(t, []string{"loki"}, set.Proxies())

	c, err := set.Tool("loki.logs")
	require.NoError(t, err)
	require.Equal(t, "loki.logs", c.Name())
	_, err = c.MCPTools(json.RawMessage(`{}`))
	require.ErrorContains(t, err, "service")
	_, err = c.MCPTools(json.RawMessage(`{"service":"a","extra":1}`))
	require.Error(t, err)

	tools, err := c.MCPTools(json.RawMessage(`{"service":"api"}`))
	require.NoError(t, err)
	require.Len(t, tools, 2)
	require.Equal(t, "query_logs", tools[0].Name)
	require.Contains(t, string(tools[0].InputSchema), "minutes")
	require.JSONEq(t, `{"type":"object"}`, string(tools[1].InputSchema))
	require.Equal(t, map[string][]string{"loki.logs": {"loki"}}, set.ToolProxies())
	out, err := tools[0].Call(core.WithToolCall(ctx, core.ToolCall{Job: "j1", Tool: "loki.logs"}), json.RawMessage(`{"minutes":7}`))
	require.NoError(t, err)
	require.Equal(t, "b\nc|200|yes", out, "the default of max_lines is 2")
	require.Equal(t, "/q?svc=api&m=7", tun.reqs[0].URL.RequestURI())
	require.Equal(t, "j1", tun.acc[0].Job, "tunnel.fetch sends the tool call, not an empty grant")
	require.Equal(t, "loki.logs", tun.acc[0].Tool)

	_, err = tools[1].Call(ctx, nil)
	require.ErrorContains(t, err, `the proxy "github" is not declared`)
	require.Len(t, tun.reqs, 1)

	c, err = set.Tool("github.x")
	require.NoError(t, err)
	require.Nil(t, c, "a bundled name is not the set's")
	_, err = set.Tool("loki.ghost")
	require.ErrorContains(t, err, "no such tool")

	px := set.SandboxProxies()
	require.Len(t, px, 1)
	require.Equal(t, "loki", px[0].Name)
	env, err := px[0].Env("http://127.0.0.1:1", "tok")
	require.NoError(t, err)
	require.Equal(t, map[string]string{"LOKI_ADDR": "http://127.0.0.1:1", "LOKI_TOKEN": "tok"}, env)
}

func TestWorkerSetSyncHashesAndSwap(t *testing.T) {
	ctx := context.Background()
	set := newSet(nil, map[string]any{"loki": nil})
	client := &fakeClient{files: map[string]string{"loki": lokiWorker}}
	require.NoError(t, set.Sync(ctx, client))
	require.NoError(t, set.Sync(ctx, client))
	require.Equal(t, sum(lokiWorker), client.calls[1]["loki"], "the second sync sends the hash held")
	_, err := set.Tool("loki.logs")
	require.NoError(t, err, "an equal hash keeps the plugin")

	// a changed file replaces the plugin
	client.files["loki"] = strings.Replace(lokiWorker, `logs: {`, `logs2: {`, 1)
	require.NoError(t, set.Sync(ctx, client))
	_, err = set.Tool("loki.logs")
	require.ErrorContains(t, err, "no such tool")
	c, err := set.Tool("loki.logs2")
	require.NoError(t, err)
	require.NotNil(t, c)
}

func TestWorkerSetDropsAPlugin(t *testing.T) {
	ctx := context.Background()
	cfg := map[string]any{"loki": map[string]any{}, "nofile": nil, "broken": nil, "badcfg": map[string]any{"nope": 1}, "ref": nil, "Bad": nil}
	client := &fakeClient{files: map[string]string{
		"loki":   lokiWorker,
		"broken": `export const tools = {`,
		"badcfg": `export const configSchema = {type: "object", additionalProperties: false, properties: {}};`,
		"ref":    `export const configSchema = {type: "object", properties: {k: {type: "string", format: "ref"}}};`,
		"Bad":    lokiWorker,
	}}
	set := newSet(nil, cfg)
	require.NoError(t, set.Sync(ctx, client))
	_, err := set.Tool("loki.logs")
	require.NoError(t, err, "the others keep working")
	for name, want := range map[string]string{"nofile": "no worker file", "broken": "broken.worker.js", "badcfg": "plugins.badcfg", "ref": "holds no secrets", "Bad": "lower-case"} {
		_, err := set.Tool(name + ".logs")
		require.ErrorContains(t, err, "is not loaded on this worker", name)
		require.ErrorContains(t, err, want, name)
	}
	require.Equal(t, []string{"loki"}, set.Proxies())
}

func TestWorkerSetFailedSyncKeepsTheSet(t *testing.T) {
	ctx := context.Background()
	set := newSet(nil, map[string]any{"loki": nil})
	client := &fakeClient{files: map[string]string{"loki": lokiWorker}}
	require.NoError(t, set.Sync(ctx, client))
	client.err = errors.New("down")
	require.ErrorContains(t, set.Sync(ctx, client), "down")
	c, err := set.Tool("loki.logs")
	require.NoError(t, err)
	require.NotNil(t, c)
}

func TestWorkerSetNothingWanted(t *testing.T) {
	client := &fakeClient{}
	set := newSet(nil, map[string]any{"github": nil})
	require.NoError(t, set.Sync(context.Background(), client))
	require.Empty(t, client.calls, "no plugin to ask for: no call")
}

func TestBundles(t *testing.T) {
	dir := writeDir(t, map[string]string{"loki.js": `export const configSchema = {type: "object"};`, "loki.worker.js": lokiWorker, "cponly.js": ``})
	ps, err := Load(dir)
	require.NoError(t, err)
	h := Bundles(ps, nil)
	ctx := context.Background()
	got, err := h.PluginBundles(ctx, map[string]string{"loki": "", "cponly": "", "ghost": ""})
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, core.PluginBundle{Name: "cponly", Error: "plugins_dir has no cponly.worker.js"}, got[0])
	require.Equal(t, "ghost", got[1].Name)
	require.NotEmpty(t, got[1].Error)
	require.Equal(t, core.PluginBundle{Name: "loki", Source: lokiWorker, SHA256: sum(lokiWorker)}, got[2])

	got, err = h.PluginBundles(ctx, map[string]string{"loki": sum(lokiWorker)})
	require.NoError(t, err)
	require.Empty(t, got, "an equal hash gets no bundle")
}

func TestWorkerSetPluginSetups(t *testing.T) {
	set := newSet(nil, map[string]any{"loki": nil})
	require.NoError(t, set.Sync(context.Background(), &fakeClient{files: map[string]string{"loki": lokiWorker}}))
	ps := set.PluginSetups()
	require.Len(t, ps, 1)
	require.Equal(t, "loki", ps[0].Plugin)
	require.Equal(t, []string{"loki"}, ps[0].Proxies)

	cmds, err := ps[0].Run(map[string]map[string]any{"loki": {"org": "acme"}})
	require.NoError(t, err)
	require.Equal(t, []string{"loki login acme"}, cmds)
	cmds, err = ps[0].Run(map[string]map[string]any{"loki": nil})
	require.NoError(t, err)
	require.Equal(t, []string{"loki login undefined"}, cmds)
	cmds, err = ps[0].Run(map[string]map[string]any{"loki": {"mode": "null"}})
	require.NoError(t, err)
	require.Nil(t, cmds)
	for _, mode := range []string{"bad", "mixed"} {
		_, err = ps[0].Run(map[string]map[string]any{"loki": {"mode": mode}})
		require.ErrorContains(t, err, "plugin loki: pluginSetup must return an array of strings or null")
	}
}

func TestWorkerSetRejectsClashingHosts(t *testing.T) {
	mk := func(name string, hosts ...string) *workerEntry {
		return &workerEntry{hash: "h", p: &scriptPlugin{name: name, sandboxProxies: []string{name}, sandboxKeys: []sandboxKey{{key: name}}, sandboxHosts: [][]string{hosts}}}
	}
	set := newSet(&fakeTunnel{}, nil)
	set.CheckAgainst([]plugin.SandboxProxy{{Name: "corp", Hosts: []string{"a.example"}}})

	// a script plugin that claims an owned host is dropped, naming both
	next := map[string]*workerEntry{"alpha": mk("alpha", "a.example"), "beta": mk("beta", "b.example"), "gamma": mk("gamma", "b.example")}
	set.checkHosts(map[string]*workerEntry{}, next)
	require.False(t, next["alpha"].live())
	require.ErrorContains(t, next["alpha"].err, `host "a.example" is claimed by proxy "corp" and by proxy "alpha"`)
	require.True(t, next["beta"].live())
	require.False(t, next["gamma"].live())
	require.ErrorContains(t, next["gamma"].err, `proxy "beta" and by proxy "gamma"`)

	// a plugin loaded before keeps its previous bundle when the new one clashes
	prev := map[string]*workerEntry{"alpha": mk("alpha", "c.example")}
	next = map[string]*workerEntry{"alpha": mk("alpha", "a.example")}
	set.checkHosts(prev, next)
	require.Same(t, prev["alpha"], next["alpha"])
}
