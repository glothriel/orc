package engine_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func waitingDef() core.Workflow {
	return def("waiting",
		script("prepare", `return { port: "ok" }`, on("ok", "w", "failed", "bad")),
		n("w", "wait", on("go", "done"), map[string]any{"event": []any{map[string]any{"type": "go"}}}),
		end("done"), endFailed("bad"))
}

func (h *harness) nodeRuns(id string) map[string]core.NodeRunStatus {
	h.t.Helper()
	runs, err := h.runs.List(h.ctx, id)
	require.NoError(h.t, err)
	out := map[string]core.NodeRunStatus{}
	for _, r := range runs {
		out[r.NodeID] = r.Status
	}
	return out
}

// TestTerminateWaiting: a workflow run waiting for an event is terminated:
// its workflow stops for good (an event, a crash and a relaunch do not
// wake it), the wait's subscription and the node run's job are cancelled,
// the node run and the workflow run end terminated. A second terminate is
// ErrWorkflowRunEnded.
func TestTerminateWaiting(t *testing.T) {
	h := newHarness(t)
	h.put(waitingDef())
	h.start("i", "waiting", nil)
	h.idle()

	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "i"))
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunTerminated, inst.Status)
	require.Equal(t, map[string]core.NodeRunStatus{"prepare": core.NodeRunDone, "w": core.NodeRunTerminated}, h.nodeRuns("i"))
	jobs, waits := h.cancelled.get()
	require.Equal(t, []string{"i/w/1"}, jobs)
	require.Equal(t, []string{"i/w/1"}, waits)
	journal := h.host.Journal("i")

	h.event("i", "w", 1, core.Event{Type: "go"})
	h.host.Crash()
	require.NoError(t, h.host.Launch(h.ctx))
	h.idle()
	require.Equal(t, journal, h.host.Journal("i"), "the workflow never runs again")
	inst, err = h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunTerminated, inst.Status)

	require.ErrorIs(t, h.eng.Terminate(h.ctx, h.host, "i"), core.ErrWorkflowRunEnded)
	require.ErrorIs(t, h.eng.Terminate(h.ctx, h.host, "nope"), core.ErrNotFound)
}

func TestTerminateEnded(t *testing.T) {
	h := newHarness(t)
	h.put(def("quick", end("done")))
	h.run("q", "quick", nil)
	require.ErrorIs(t, h.eng.Terminate(h.ctx, h.host, "q"), core.ErrWorkflowRunEnded)
	inst, err := h.inst.Get(h.ctx, "q")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, "no change")
}

// TestTerminateMapParent: terminating a parent terminates its running
// map children; the finished ones keep their status. The parent's map
// items record the children's ends its cancelled workflow no longer
// receives: a terminated child is a failed item.
func TestTerminateMapParent(t *testing.T) {
	h := newHarness(t)
	h.put(waitingChild(), mapParent(nil, `[{ id: "a" }, { id: "b" }, { id: "c" }]`))
	h.start("p", "parent", nil)
	h.idle()
	h.event("p/fan/a", "w", 1, core.Event{Type: "go"})
	h.wait("p/fan/a")
	h.idle()

	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "p"))
	require.Equal(t, map[string]core.WorkflowRunStatus{
		"p/fan/a": core.WorkflowRunSuccess, "p/fan/b": core.WorkflowRunTerminated, "p/fan/c": core.WorkflowRunTerminated,
	}, h.children("p"))
	inst, err := h.inst.Get(h.ctx, "p")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunTerminated, inst.Status)
	require.Equal(t, core.NodeRunTerminated, h.nodeRuns("p")["fan"])
	require.Equal(t, core.NodeRunTerminated, h.nodeRuns("p/fan/b")["w"])
	_, waits := h.cancelled.get()
	require.ElementsMatch(t, []string{"p/fan/1", "p/fan/b/w/1", "p/fan/c/w/1"}, waits)
	exp, err := h.maps.Get(h.ctx, "p", "fan")
	require.NoError(t, err)
	items := map[string]core.MapItemStatus{}
	for _, it := range exp.Items {
		items[it.Key] = it.Status
	}
	require.Equal(t, map[string]core.MapItemStatus{"a": core.MapItemDone, "b": core.MapItemFailed, "c": core.MapItemFailed}, items)
}

// TestTerminateMapChild: a terminated child is a failed item for its
// parent, which goes on.
func TestTerminateMapChild(t *testing.T) {
	h := newHarness(t)
	h.put(waitingChild(), mapParent(nil, `[{ id: "a" }, { id: "b" }]`))
	h.start("p", "parent", nil)
	h.idle()
	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "p/fan/b"))
	h.event("p/fan/a", "w", 1, core.Event{Type: "go"})
	inst := h.wait("p")
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Equal(t, "failed", h.state("p").Ports["fan"])
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/fan/a": core.WorkflowRunSuccess, "p/fan/b": core.WorkflowRunTerminated}, h.children("p"))
}
