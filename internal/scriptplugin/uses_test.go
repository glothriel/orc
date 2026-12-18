package scriptplugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

const usesJS = `
export const uses = ["fake.token", "fake.fail"];
export const configSchema = {type: "object", additionalProperties: false, required: ["url"], properties: {url: {type: "string"}}};
export const proxies = { usesy: {
  url: (cfg) => cfg.url,
  prepare(cfg, { req }) { req.headers["x-token"] = fake.token({scope: "a"}); },
} };
export const nodes = {
  call: { params: {type: "object"}, ports: ["ok"],
    async run(cfg, params, { fetch }) {
      if (params.mode === "fail") { try { fake.fail(); } catch (e) { return { port: "ok", output: { error: String(e) } }; } }
      if (params.mode === "undeclared") { return { port: "ok", output: { t: typeof other } }; }
      const r = await fetch("usesy", "/x");
      return { port: "ok", output: { token: fake.token(), echoed: r.json() } };
    } },
};
export const hook = (cfg, { body }) => { if (fake.token() !== "wide") { throw new Error("bad"); } return { events: [] }; };
`

func usesDeps(pool *plugin.FunctionPool) plugin.PluginDeps {
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock), Functions: pool}
}

func fakeContribution() plugin.Contribution {
	return plugin.Contribution{
		ScriptFunctions: map[string]cp.ScriptFunc{
			"fake.token": func(_ context.Context, args []any) (any, error) {
				if len(args) > 0 {
					return "scoped", nil
				}
				return "wide", nil
			},
			"fake.fail": func(context.Context, []any) (any, error) { return nil, errors.New("nope") },
		},
		ScriptPluginFunctions: []string{"fake.token", "fake.fail"},
	}
}

func TestUsesFunctionsInScripts(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token":"` + r.Header.Get("X-Token") + `"}`))
	}))
	defer up.Close()
	ps, err := Load(writeDir(t, map[string]string{"usesy.js": usesJS}))
	require.NoError(t, err)
	require.Equal(t, []string{"fake.token", "fake.fail"}, ps[0].Offline(mapDecoder{}).UsedFunctions)

	pool := plugin.NewFunctionPool()
	c, err := ps[0].Build(usesDeps(pool), mapDecoder{"url": up.URL})
	require.NoError(t, err)
	// the provider is built after the script plugin: found at call time
	pool.Register(fakeContribution())

	run := func(mode string) (core.Outcome, error) {
		x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
		return c.NodeTypes["usesy.call"].Execute(context.Background(), x, core.NodeSpec{ID: "n", Type: "usesy.call", Attrs: map[string]any{"mode": mode}})
	}
	out, err := run("ok")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"token": "wide", "echoed": map[string]any{"token": "scoped"}}, out.Output)

	out, err = run("fail")
	require.NoError(t, err)
	require.Contains(t, out.Output["error"], "fake.fail: nope")

	rec := httptest.NewRecorder()
	res := c.Hook.ServeHook(rec, httptest.NewRequest(http.MethodPost, "/hooks/usesy", strings.NewReader(`{}`)), "")
	require.Equal(t, http.StatusOK, rec.Code, res)
}

func TestUsesUndeclaredAndMissing(t *testing.T) {
	src := `
export const uses = ["fake.token"];
export const nodes = { call: { params: {type: "object"}, ports: ["ok"],
  run(cfg, params) { return { port: "ok", output: { v: fake.fail() } }; } } };
`
	ps, err := Load(writeDir(t, map[string]string{"usesy.js": src}))
	require.NoError(t, err)
	pool := plugin.NewFunctionPool()
	pool.Register(fakeContribution())
	c, err := ps[0].Build(usesDeps(pool), mapDecoder{})
	require.NoError(t, err)
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	_, err = c.NodeTypes["usesy.call"].Execute(context.Background(), x, core.NodeSpec{ID: "n", Type: "usesy.call", Attrs: map[string]any{}})
	require.ErrorContains(t, err, "fail")

	// a declared function nothing offers throws when called
	ps, err = Load(writeDir(t, map[string]string{"usesy.js": `
export const uses = ["fake.token"];
export const nodes = { call: { params: {type: "object"}, ports: ["ok"], run() { return { port: "ok", output: { v: fake.token() } }; } } };`}))
	require.NoError(t, err)
	c, err = ps[0].Build(usesDeps(plugin.NewFunctionPool()), mapDecoder{})
	require.NoError(t, err)
	_, err = c.NodeTypes["usesy.call"].Execute(context.Background(), x, core.NodeSpec{ID: "n", Type: "usesy.call", Attrs: map[string]any{}})
	require.ErrorContains(t, err, "no plugin offers")
}

func TestUsesLoadErrors(t *testing.T) {
	for name, src := range map[string]string{
		"not a list": `export const uses = "github.token";`,
		"not a name": `export const uses = ["token"];`,
		"not string": `export const uses = [1];`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeDir(t, map[string]string{"usesy.js": src}))
			require.ErrorContains(t, err, `"uses"`)
		})
	}
	_, err := Load(writeDir(t, map[string]string{"usesy.worker.js": `export const uses = ["github.token"];`}))
	require.ErrorContains(t, err, `unknown export "uses"`)
	_, err = loadExtension("github", "k", `export const uses = ["github.token"];`)
	require.ErrorContains(t, err, `unknown export "uses"`)
}
