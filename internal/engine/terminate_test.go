package engine_test

import (
	"context"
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

// startedControl is a workflow control for a child that is started but has
// not recorded its workflow run yet: Cancel of a started ID succeeds, and
// its gate runs at that moment (the child may record itself right then).
type startedControl struct {
	core.WorkflowControl
	started map[string]bool
	gate    func(id string)
}

func (c startedControl) Cancel(ctx context.Context, id string) error {
	if !c.started[id] {
		return c.WorkflowControl.Cancel(ctx, id) //nolint:wrapcheck // test double
	}
	if c.gate != nil {
		c.gate(id)
	}
	return nil
}

// TestTerminateMapUnrecordedChild: a running item whose child has no workflow
// run record is settled by its ChildID. A child the workflow host started is
// cancelled and its item fails, also when its record appears at that moment
// (it is terminated). A child the host does not know never started: the item
// is pending again with the state it had before the start (Attempt and
// ChildID of the previous attempt), for a first attempt and a retried one.
func TestTerminateMapUnrecordedChild(t *testing.T) {
	items := func() []core.MapItem {
		return []core.MapItem{
			{Key: "a", ChildID: "p/fan/a", Attempt: 1, Status: core.MapItemRunning},
			{Key: "b", ChildID: "p/fan/b@2", Attempt: 2, Status: core.MapItemRunning},
		}
	}
	type result struct {
		status  core.MapItemStatus
		attempt int
		childID string
	}
	tests := []struct {
		name    string
		started bool
		appears bool
		want    map[string]result
	}{
		{"never started", false, false, map[string]result{
			"a": {core.MapItemPending, 0, ""},
			"b": {core.MapItemPending, 1, "p/fan/b"},
		}},
		{"started", true, false, map[string]result{
			"a": {core.MapItemFailed, 1, "p/fan/a"},
			"b": {core.MapItemFailed, 2, "p/fan/b@2"},
		}},
		{"started and recorded meanwhile", true, true, map[string]result{
			"a": {core.MapItemFailed, 1, "p/fan/a"},
			"b": {core.MapItemFailed, 2, "p/fan/b@2"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(waitingDef())
			h.start("p", "waiting", nil)
			h.idle()
			require.NoError(t, h.maps.Upsert(h.ctx, core.MapExpansion{WorkflowRunID: "p", NodeID: "fan", Items: items()}))
			ctl := startedControl{WorkflowControl: h.host, started: map[string]bool{}}
			if tt.started {
				ctl.started["p/fan/a"], ctl.started["p/fan/b@2"] = true, true
			}
			if tt.appears {
				ctl.gate = func(id string) {
					require.NoError(t, h.inst.Create(h.ctx, core.WorkflowRun{ID: id, ParentID: "p", Status: core.WorkflowRunRunning}))
				}
			}
			require.NoError(t, h.eng.Terminate(h.ctx, ctl, "p"))

			exp, err := h.maps.Get(h.ctx, "p", "fan")
			require.NoError(t, err)
			got := map[string]result{}
			for _, it := range exp.Items {
				got[it.Key] = result{it.Status, it.Attempt, it.ChildID}
			}
			require.Equal(t, tt.want, got)
			if tt.appears {
				for _, id := range []string{"p/fan/a", "p/fan/b@2"} {
					c, err := h.inst.Get(h.ctx, id)
					require.NoError(t, err)
					require.Equal(t, core.WorkflowRunTerminated, c.Status)
				}
			}
		})
	}
}
