package engine_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// TestNowIsNodeRunStart: `now` is the start of the current node run as an
// RFC 3339 UTC string, and Date.now stays denied.
func TestNowIsNodeRunStart(t *testing.T) {
	h := newHarness(t)
	h.put(def("now",
		script("a", `return { port: "ok", vars: { seen: now, ms: Date.parse(now) } }`, on("ok", "done", "failed", "bad")),
		end("done"), endFailed("bad")))
	inst := h.run("n", "now", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("n")
	require.Equal(t, "2026-01-01T00:00:00Z", st.Vars["seen"])

	h2 := newHarness(t)
	h2.put(def("deny",
		script("a", `return { port: "ok", vars: { x: Date.now() } }`, on("ok", "done", "failed", "bad")),
		end("done"), endFailed("bad")))
	inst = h2.run("d", "deny", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
}
