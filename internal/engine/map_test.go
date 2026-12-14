package engine_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

// quickChild ends at once; it fails when input.fail is true.
func quickChild() core.Workflow {
	d := def("child",
		script("work", `return { port: input.fail ? "fail" : "ok", output: input.key }`,
			on("ok", "done", "fail", "bad", "failed", "bad")),
		end("done"), endFailed("bad"))
	d.Output = map[string]any{"key": "{{nodes.work.output}}", "up": "{{input.up}}"}
	return d
}

// waitingChild waits for a "go" event before ending.
func waitingChild() core.Workflow {
	return def("child", n("w", "wait", on("go", "done"), map[string]any{"event": []any{map[string]any{"type": "go"}}}), end("done"))
}

func mapParent(attrs map[string]any, tasks string) core.Workflow {
	base := map[string]any{
		"items": "{{vars.tasks}}", "key": "{{item.id}}", "run": "child",
		"with": map[string]any{"key": "{{item.id}}", "fail": "{{!!item.fail}}", "up": "{{needs_results}}"},
	}
	for k, v := range attrs {
		base[k] = v
	}
	return def("parent",
		script("prepare", `return { port: "ok", vars: { tasks: `+tasks+` } }`, on("ok", "fan", "failed", "bad")),
		n("fan", "map", on("done", "done", "failed", "bad", "invalid", "invalid"), base),
		end("done"), endFailed("bad"), endFailed("invalid"))
}

func childOrder(journal []string) []string {
	var out []string
	for _, e := range journal {
		if id, ok := strings.CutPrefix(e, "child:p/fan/"); ok {
			out = append(out, id)
		}
	}
	return out
}

func TestMapMatrixWithoutNeeds(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(nil, `[{ id: "a" }, { id: "b" }, { id: "c" }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("p")
	require.Equal(t, "done", st.Ports["fan"])
	require.Equal(t, map[string]any{
		"a": map[string]any{"key": "a", "up": map[string]any{}},
		"b": map[string]any{"key": "b", "up": map[string]any{}},
		"c": map[string]any{"key": "c", "up": map[string]any{}},
	}, st.Outputs["fan"]["results"])
	requireDeclared(t, st.Outputs["fan"])
	require.Equal(t, []any{}, st.Outputs["fan"]["failed"])
	require.Equal(t, []any{}, st.Outputs["fan"]["blocked"])
	// all three start before any result is received
	journal := h.host.Journal("p")
	require.Equal(t, []string{"a", "b", "c"}, childOrder(journal))
	firstRecv := slices.Index(journal, "recv:child")
	require.Greater(t, firstRecv, slices.Index(journal, "child:p/fan/c"))
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/fan/a": core.WorkflowRunSuccess, "p/fan/b": core.WorkflowRunSuccess, "p/fan/c": core.WorkflowRunSuccess}, h.children("p"))
	exp, err := h.maps.Get(h.ctx, "p", "fan")
	require.NoError(t, err)
	require.Len(t, exp.Items, 3)
	require.Equal(t, "hash-child", exp.RunHash)
}

func TestMapDAGOrder(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(map[string]any{"needs": "{{item.deps}}"},
		`[{ id: "d", deps: ["b", "c"] }, { id: "a" }, { id: "b", deps: ["a"] }, { id: "c", deps: ["a"] }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	journal := h.host.Journal("p")
	order := childOrder(journal)
	require.Equal(t, "a", order[0])
	require.ElementsMatch(t, []string{"b", "c"}, order[1:3])
	require.Equal(t, "d", order[3])
	start := slices.Index(journal, "child:p/fan/d")
	require.Greater(t, start, slices.Index(journal, "fan#1/result:b"))
	require.Greater(t, start, slices.Index(journal, "fan#1/result:c"))
	// needs_results carries the outputs of the predecessors
	res := h.state("p").Outputs["fan"]["results"].(map[string]any)
	up := res["d"].(map[string]any)["up"].(map[string]any)
	require.Equal(t, []string{"b", "c"}, slices.Sorted(func(yield func(string) bool) {
		for k := range up {
			if !yield(k) {
				return
			}
		}
	}))
}

func TestMapConcurrencyLimits(t *testing.T) {
	tests := []struct {
		name  string
		attrs map[string]any
		tasks string
		// waves lists the children running after each release, in order
		waves [][]string
	}{
		{
			name:  "total",
			attrs: map[string]any{"concurrency": map[string]any{"total": 2.0}},
			tasks: `[{ id: "a" }, { id: "b" }, { id: "c" }, { id: "d" }]`,
			waves: [][]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"d"}},
		},
		{
			name:  "per group",
			attrs: map[string]any{"group": "{{item.g}}", "concurrency": map[string]any{"per_group": 1.0}},
			tasks: `[{ id: "a", g: "x" }, { id: "b", g: "x" }, { id: "c", g: "y" }, { id: "d", g: "y" }]`,
			waves: [][]string{{"a", "c"}, {"b", "c"}, {"c"}, {"d"}},
		},
		{
			name:  "group defaults to one per group",
			attrs: map[string]any{"group": "{{item.g}}"},
			tasks: `[{ id: "a", g: "x" }, { id: "b", g: "x" }, { id: "c", g: "y" }]`,
			waves: [][]string{{"a", "c"}, {"b", "c"}, {"c"}},
		},
		{
			name:  "total and per group",
			attrs: map[string]any{"group": "{{item.g}}", "concurrency": map[string]any{"total": 1.0, "per_group": 2.0}},
			tasks: `[{ id: "a", g: "x" }, { id: "b", g: "x" }]`,
			waves: [][]string{{"a"}, {"b"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(waitingChild(), mapParent(tt.attrs, tt.tasks))
			h.start("p", "parent", nil)
			for _, wave := range tt.waves {
				h.idle()
				var running []string
				for id, status := range h.children("p") {
					if status == core.WorkflowRunRunning {
						running = append(running, strings.TrimPrefix(id, "p/fan/"))
					}
				}
				require.ElementsMatch(t, wave, running)
				h.event("p/fan/"+wave[0], "w", 1, core.Event{Type: "go"})
			}
			inst := h.wait("p")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
		})
	}
}

func TestMapFailureBlocksOnlyDescendants(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(map[string]any{"needs": "{{item.deps}}"},
		`[{ id: "a", fail: true }, { id: "b", deps: ["a"] }, { id: "c" }, { id: "d", deps: ["b"] }, { id: "e", deps: ["c"] }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	st := h.state("p")
	require.Equal(t, "failed", st.Ports["fan"])
	out := st.Outputs["fan"]
	require.Equal(t, []any{"a"}, out["failed"])
	require.Equal(t, []any{"b", "d"}, out["blocked"])
	require.Equal(t, "failed items: a; blocked: b, d", out["error"])
	requireDeclared(t, out)
	require.Equal(t, "failed items: a; blocked: b, d", st.Failure.Error)
	require.Equal(t, []string{"c", "e"}, slices.Sorted(func(yield func(string) bool) {
		for k := range out["results"].(map[string]any) {
			if !yield(k) {
				return
			}
		}
	}))
	require.Equal(t, map[string]core.WorkflowRunStatus{
		"p/fan/a": core.WorkflowRunFailed, "p/fan/c": core.WorkflowRunSuccess, "p/fan/e": core.WorkflowRunSuccess,
	}, h.children("p"), "blocked items never start")
	exp, err := h.maps.Get(h.ctx, "p", "fan")
	require.NoError(t, err)
	statuses := map[string]core.MapItemStatus{}
	for _, it := range exp.Items {
		statuses[it.Key] = it.Status
	}
	require.Equal(t, map[string]core.MapItemStatus{"a": "failed", "b": "blocked", "c": "done", "d": "blocked", "e": "done"}, statuses)
}

// TestMapReentry: re-entering the same map starts only keys that are not
// done; children with the same ID are never created twice; a failed key
// runs again as a new attempt.
func TestMapReentry(t *testing.T) {
	h := newHarness(t)
	parent := def("parent",
		script("prepare", `return { port: "ok", vars: { tasks: [{ id: "a" }, { id: "b", fail: true }] } }`, on("ok", "fan", "failed", "bad")),
		n("fan", "map", on("done", "check", "failed", "grow", "invalid", "bad"), map[string]any{
			"items": "{{vars.tasks}}", "key": "{{item.id}}", "run": "child",
			"with": map[string]any{"key": "{{item.id}}", "fail": "{{!!item.fail}}"},
		}),
		script("grow", `return { port: "ok", vars: { tasks: [{ id: "a" }, { id: "b" }, { id: "R1" }] } }`, on("ok", "fan", "failed", "bad")),
		script("check", `return { port: Object.keys(nodes.fan.results).length === 3 ? "ok" : "no" }`, on("ok", "done", "no", "bad", "failed", "bad")),
		end("done"), endFailed("bad"))
	h.put(quickChild(), parent)
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"a", "b", "b@2", "R1"}, childOrder(h.host.Journal("p")))
	require.Equal(t, map[string]core.WorkflowRunStatus{
		"p/fan/a": core.WorkflowRunSuccess, "p/fan/b": core.WorkflowRunFailed, "p/fan/b@2": core.WorkflowRunSuccess, "p/fan/R1": core.WorkflowRunSuccess,
	}, h.children("p"))
	require.Equal(t, 2, h.state("p").NodeRuns["fan"])
	exp, err := h.maps.Get(h.ctx, "p", "fan")
	require.NoError(t, err)
	for _, it := range exp.Items {
		require.Equal(t, core.MapItemDone, it.Status, it.Key)
	}
}

func TestMapInvalid(t *testing.T) {
	tests := []struct {
		name    string
		attrs   map[string]any
		tasks   string
		wantErr string
	}{
		{"needs cycle", map[string]any{"needs": "{{item.deps}}"}, `[{ id: "a", deps: ["b"] }, { id: "b", deps: ["a"] }]`, "needs cycle"},
		{"self need", map[string]any{"needs": "{{item.deps}}"}, `[{ id: "a", deps: ["a"] }]`, "needs cycle"},
		{"unknown need", map[string]any{"needs": "{{item.deps}}"}, `[{ id: "a", deps: ["zz"] }]`, `item "a" needs unknown key "zz"`},
		{"needs not a list", map[string]any{"needs": "{{item.deps}}"}, `[{ id: "a", deps: "b" }]`, "needs must be a list"},
		{"duplicate key", nil, `[{ id: "a" }, { id: "a" }]`, `duplicate key "a"`},
		{"items not a list", map[string]any{"items": "{{vars.tasks[0]}}"}, `[{ id: "a" }]`, "items must be a list"},
		{"empty key", map[string]any{"key": "{{item.name}}"}, `[{ id: "a" }]`, "key must be a non-empty string or number"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(quickChild(), mapParent(tt.attrs, tt.tasks))
			inst := h.run("p", "parent", nil)
			require.Equal(t, core.WorkflowRunFailed, inst.Status)
			st := h.state("p")
			require.Equal(t, "invalid", st.Ports["fan"])
			errs := st.Outputs["fan"]["errors"].([]any)
			require.Contains(t, errs[0], tt.wantErr)
			requireDeclared(t, st.Outputs["fan"])
			require.Empty(t, h.children("p"))
		})
	}
}

func TestMapNumericKeysAndRenderErrors(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(map[string]any{"key": "{{item.n}}", "with": map[string]any{"key": "{{String(item.n)}}"}}, `[{ n: 1 }, { n: 2.5 }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"1", "2.5"}, childOrder(h.host.Journal("p")))

	for _, attrs := range []map[string]any{
		{"items": "{{nope}}"},
		{"key": "{{nope}}"},
		{"needs": "{{nope}}"},
		{"group": "{{nope}}"},
		{"with": map[string]any{"x": "{{nope}}"}},
		{"run": "missing"},
	} {
		h := newHarness(t)
		h.put(quickChild(), mapParent(attrs, `[{ id: "a" }]`))
		inst := h.run("p", "parent", nil)
		require.Equal(t, core.WorkflowRunFailed, inst.Status)
		require.Equal(t, "failed", h.state("p").Ports["fan"], attrs)
	}
}

// requireDeclared fails when a map output has a key the definition lacks.
func requireDeclared(t *testing.T, out map[string]any) {
	t.Helper()
	known := map[string]bool{}
	for _, f := range (&nodes.Map{}).Definition().Outputs {
		known[f.Name] = true
	}
	for k := range out {
		require.True(t, known[k], "map output key %q is not declared", k)
	}
}
