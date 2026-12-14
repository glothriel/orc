package engine_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/engine"
)

// TestFailureBudget: an exhausted budget is recorded with its name and
// max and is visible as failure to the following nodes.
func TestFailureBudget(t *testing.T) {
	h := newHarness(t)
	d := def("d",
		script("start", `return { port: failure === null ? "ok" : "no" }`, on("ok", "loop", "no", "bad", "failed", "bad")),
		core.NodeSpec{ID: "loop", Type: "script", Budget: "b", On: on("again", "loop", "exhausted", "report", "failed", "bad"),
			Attrs: map[string]any{"code": `return { port: "again" }`}},
		script("report", `return { port: "ok", vars: { seen: failure } }`, on("ok", "done", "failed", "bad")),
		end("done"), endFailed("bad"))
	d.Budgets = map[string]core.Budget{"b": {Max: 2}}
	h.put(d)
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	require.Equal(t, &core.Failure{Node: "loop", Number: 3, Port: engine.PortExhausted, Budget: &core.FailureBudget{Name: "b", Max: 2},
		Error: "budget exhausted: b (2/2)"}, st.Failure, "kept after other nodes succeeded")
	require.Equal(t, map[string]any{"node": "loop", "number": 3.0, "port": "exhausted", "budget": map[string]any{"name": "b", "max": 2.0},
		"error": "budget exhausted: b (2/2)"}, st.Vars["seen"])
}

// TestFailureReplacedAndCleared: a failed node records its error, a later
// failure replaces it, and a later node run of the failed node leaving
// through another port clears it.
func TestFailureReplacedAndCleared(t *testing.T) {
	h := newHarness(t)
	h.put(def("d",
		script("a", `if (!vars.tries) { throw new Error("boom") } return { port: "ok" }`, on("ok", "check", "failed", "handle")),
		script("handle", `return { port: "retry", vars: { tries: 1, first: failure } }`, on("retry", "a", "failed", "bad")),
		script("check", `return { port: failure === null ? "ok" : "no" }`, on("ok", "b", "no", "bad", "failed", "bad")),
		core.NodeSpec{ID: "b", Type: "script", On: on("ok", "c", "failed", "c"), Attrs: map[string]any{"code": `return { port: "ok" }`},
			Set: map[string]any{"x": "{{nope.y}}"}},
		script("c", `return { port: "other", vars: { second: failure } }`, on("other", "done", "failed", "bad")),
		end("done"), endFailed("bad")))
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	first := st.Vars["first"].(map[string]any)
	require.Equal(t, "a", first["node"])
	require.Equal(t, "failed", first["port"])
	require.Nil(t, first["budget"])
	require.Contains(t, first["error"], "boom")
	require.Equal(t, 1, st.NodeRuns["check"], "a succeeded on its second number and cleared the failure")
	second := st.Vars["second"].(map[string]any)
	require.Equal(t, "b", second["node"], "a set render error is a failure")
	require.Contains(t, second["error"], "render set")
	require.Equal(t, "b", st.Failure.Node, "another node succeeding does not clear it")
}

// TestFailurePortOfType: a port the node type marks as a failure (map
// invalid) is recorded; failure is null in the scope before any failure.
func TestFailurePortOfType(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(map[string]any{"key": "{{item.name}}"}, `[{ id: "a" }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	st := h.state("p")
	require.Equal(t, "fan", st.Failure.Node)
	require.Equal(t, "invalid", st.Failure.Port)
	require.Contains(t, st.Failure.Error, "key must be a non-empty string or number")
	runs, err := h.runs.List(h.ctx, "p")
	require.NoError(t, err)
	for _, r := range runs {
		if r.NodeID == "fan" {
			require.Equal(t, core.NodeRunFailed, r.Status)
		}
	}
}
