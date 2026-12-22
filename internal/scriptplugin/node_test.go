package scriptplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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

const nodeJS = `
export const configSchema = {
  type: "object", additionalProperties: false, required: ["url"],
  properties: { url: { type: "string" } },
};
export const proxies = { nodey: { url: (cfg) => cfg.url } };
export const nodes = {
  probe: {
    summary: "Probes a thing.",
    params: {
      type: "object", additionalProperties: false, required: ["path"],
      properties: {
        path: { type: "string", description: "The path." },
        retries: { type: "integer", default: 3 },
      },
    },
    ports: ["found", "missing"],
    async run(cfg, params, { fetch }) {
      globalThis.runs = (globalThis.runs || 0) + 1;
      if (params.path === "/boom") throw new Error("boom");
      if (params.path === "/badport") return { port: "nope" };
      if (params.path === "/two") { await fetch("nodey", "/a"); await fetch("nodey", "/b"); }
      if (params.path === "/foreign") { await fetch("other", "/a"); }
      const r = await fetch("nodey", params.path);
      return { port: r.status === 200 ? "found" : "missing", output: { retries: params.retries, body: r.json() } };
    },
  },
  quiet: {
    params: { type: "object", additionalProperties: false },
    run() { return { output: { ok: true } }; },
  },
};
`

// recorder is a core.Durable that records steps and replays them.
type recorder struct{ steps map[string][]byte }

func (r *recorder) Step(ctx context.Context, name string, fn core.StepFunc, out any) error {
	b, ok := r.steps[name]
	if !ok {
		v, err := fn(ctx)
		if err != nil {
			return err
		}
		if b, err = json.Marshal(v); err != nil {
			return err
		}
		r.steps[name] = b
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (*recorder) Recv(context.Context, string, time.Duration, any) (bool, error) { return false, nil }
func (*recorder) Send(context.Context, string, string, any) error                { return nil }
func (*recorder) StartChild(context.Context, core.RunInput) error                { return nil }

func buildNodes(t *testing.T, upstream string) plugin.Contribution {
	t.Helper()
	ps, err := Load(writeDir(t, map[string]string{"nodey.js": nodeJS}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": upstream})
	require.NoError(t, err)
	return c
}

func exec(t *testing.T, nt core.NodeType, d core.Durable, attrs map[string]any) (core.Outcome, error) {
	t.Helper()
	spec := core.NodeSpec{ID: "n", Type: "nodey.probe", Attrs: attrs}
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: d, Eval: expr.New(0),
		Env: core.EvalEnv{Scope: map[string]any{"input": map[string]any{"p": "/ok"}}}}
	return nt.Execute(context.Background(), x, spec)
}

func TestNodePortsAndValidate(t *testing.T) {
	c := buildNodes(t, "http://up.example")
	probe, quiet := c.NodeTypes["nodey.probe"], c.NodeTypes["nodey.quiet"]
	require.Equal(t, []string{"found", "missing"}, probe.Ports(core.NodeSpec{}))
	require.Empty(t, quiet.Ports(core.NodeSpec{}))

	spec := func(attrs map[string]any) core.NodeSpec {
		return core.NodeSpec{ID: "n", Line: 7, Attrs: attrs}
	}
	require.Empty(t, probe.Validate(spec(map[string]any{"path": "/x", "retries": 2}), nil))
	require.Empty(t, probe.Validate(spec(map[string]any{"path": "{{ input.p }}", "retries": "{{ input.r }}"}), nil))
	for _, attrs := range []map[string]any{
		{}, {"path": 1}, {"path": "/x", "extra": true}, {"path": "/x", "retries": "many"},
	} {
		probs := probe.Validate(spec(attrs), nil)
		require.Len(t, probs, 1, attrs)
		require.Equal(t, 7, probs[0].Line)
	}
	off := Offline(t)
	require.Equal(t, "nodey.probe", off.Definitions.Nodes[0].Type)
	require.Equal(t, "Probes a thing.", off.Definitions.Nodes[0].Summary)
	require.Equal(t, []core.Port{{Name: "found"}, {Name: "missing"}}, off.Definitions.Nodes[0].Ports)
}

// Offline builds the offline contribution of the node fixture.
func Offline(t *testing.T) plugin.Contribution {
	t.Helper()
	ps, err := Load(writeDir(t, map[string]string{"nodey.js": nodeJS}))
	require.NoError(t, err)
	return ps[0].Offline(mapDecoder{})
}

func TestNodeExecute(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/gone" {
			w.WriteHeader(404)
		}
		_, _ = w.Write([]byte(`{"p":"` + r.URL.Path + `"}`))
	}))
	defer up.Close()
	c := buildNodes(t, up.URL)
	probe := c.NodeTypes["nodey.probe"]

	d := &recorder{steps: map[string][]byte{}}
	out, err := exec(t, probe, d, map[string]any{"path": "{{ input.p }}"})
	require.NoError(t, err)
	require.Equal(t, "found", out.Port)
	require.Equal(t, map[string]any{"retries": 3.0, "body": map[string]any{"p": "/ok"}}, out.Output)
	require.EqualValues(t, 1, hits.Load())

	// a replay returns the recorded result and does not run the script
	out, err = exec(t, probe, d, map[string]any{"path": "{{ input.p }}"})
	require.NoError(t, err)
	require.Equal(t, "found", out.Port)
	require.EqualValues(t, 1, hits.Load())

	out, err = exec(t, probe, &recorder{steps: map[string][]byte{}}, map[string]any{"path": "/gone"})
	require.NoError(t, err)
	require.Equal(t, "missing", out.Port)

	for path, msg := range map[string]string{
		"/boom": "boom", "/badport": `port "nope"`, "/two": "only once", "/foreign": "not a proxy",
	} {
		_, err = exec(t, probe, &recorder{steps: map[string][]byte{}}, map[string]any{"path": path})
		require.ErrorContains(t, err, msg, path)
	}
	_, err = exec(t, probe, &recorder{steps: map[string][]byte{}}, map[string]any{"path": 5})
	require.ErrorContains(t, err, "params")

	out, err = exec(t, c.NodeTypes["nodey.quiet"], &recorder{steps: map[string][]byte{}}, map[string]any{})
	require.NoError(t, err)
	require.Empty(t, out.Port)
	require.Equal(t, map[string]any{"ok": true}, out.Output)
}

func TestNodeFetchThroughProxyWithPrepare(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"auth":"` + r.Header.Get("X-Prepared") + `"}`))
	}))
	defer up.Close()
	src := `
export const configSchema = {type: "object", additionalProperties: false, required: ["url"], properties: {url: {type: "string"}}};
export const proxies = { prep: { url: (cfg) => cfg.url, prepare(cfg, { req }) { req.headers["x-prepared"] = "yes"; } } };
export const nodes = { go: { params: {type: "object"}, ports: ["ok"],
  async run(cfg, params, { fetch }) { const r = await fetch("prep", "/x"); return { port: "ok", output: r.json() }; } } };
`
	ps, err := Load(writeDir(t, map[string]string{"prep.js": src}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": up.URL})
	require.NoError(t, err)
	spec := core.NodeSpec{ID: "n", Type: "prep.go", Attrs: map[string]any{}}
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	out, err := c.NodeTypes["prep.go"].Execute(context.Background(), x, spec)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"auth": "yes"}, out.Output)
}

const settingsSrc = `
export const configSchema = {type: "object", additionalProperties: false, required: ["url"], properties: {url: {type: "string"}}};
export const proxies = { gate: { url: (cfg) => cfg.url, prepare(cfg, { req, grant, refuse }) {
  const settings = grant.access.gate || {};
  if (settings.use === false) refuse("not for this job");
  req.headers["x-settings"] = JSON.stringify(settings);
} } };
export const nodes = { go: { params: {type: "object"}, ports: ["ok"],
  async run(cfg, params, { fetch }) { const r = await fetch("gate", "/x"); return { port: "ok", output: r.json() }; } } };
`

func buildSettings(t *testing.T, url string) plugin.Contribution {
	t.Helper()
	ps, err := Load(writeDir(t, map[string]string{"gate.js": settingsSrc}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": url})
	require.NoError(t, err)
	return c
}

func TestProxyPrepareSettings(t *testing.T) {
	c := buildSettings(t, "http://up.example")
	px := c.Proxies["gate"]
	prep := func(access map[string]map[string]any) (*http.Request, error) {
		req, _ := http.NewRequest(http.MethodGet, "http://sandbox/x", nil)
		return req, px.Prepare(context.Background(), "w", core.JobGrant{Access: access}, req)
	}
	req, err := prep(map[string]map[string]any{"gate": nil})
	require.NoError(t, err)
	require.Equal(t, "{}", req.Header.Get("X-Settings"))
	req, err = prep(map[string]map[string]any{"gate": {"use": true}})
	require.NoError(t, err)
	require.Equal(t, `{"use":true}`, req.Header.Get("X-Settings"))
	_, err = prep(map[string]map[string]any{"gate": {"use": false}})
	require.ErrorIs(t, err, cp.ErrRefused)
	require.Contains(t, err.Error(), "not for this job")
}

func TestNestedPrepareGetsEmptySettings(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"s":` + r.Header.Get("X-Settings") + `}`))
	}))
	defer up.Close()
	c := buildSettings(t, up.URL)
	spec := core.NodeSpec{ID: "n", Type: "gate.go", Attrs: map[string]any{}}
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	out, err := c.NodeTypes["gate.go"].Execute(context.Background(), x, spec)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"s": map[string]any{}}, out.Output)
}
