package engine_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// interruptible is a workflow waiting for an event; its wait routes
// interrupted to a handler: a comment (script), then an end node. route
// false leaves interrupted unconnected.
func interruptibleDef(route bool) core.Workflow {
	waitOn := on("go", "done")
	if route {
		waitOn[core.PortInterrupted] = "comment"
	}
	return def("interruptible",
		script("prepare", `return { port: "ok" }`, on("ok", "w", "failed", "bad")),
		n("w", "wait", waitOn, map[string]any{"event": []any{map[string]any{"type": "go"}}}),
		script("comment", `return { port: "ok", vars: { commented: true } }`, on("ok", "bad", "failed", "bad")),
		end("done"), endFailed("bad"))
}

// ports returns the port of each node's last node run.
func (h *harness) ports(id string) map[string]string {
	h.t.Helper()
	runs, err := h.runs.List(h.ctx, id)
	require.NoError(h.t, err)
	out := map[string]string{}
	for _, r := range runs {
		out[r.NodeID] = r.Port
	}
	return out
}

func (h *harness) status(id string) core.WorkflowRunStatus {
	h.t.Helper()
	inst, err := h.inst.Get(h.ctx, id)
	require.NoError(h.t, err)
	return inst.Status
}

// TestInterruptWait: a wait is cut short (its subscription cancelled),
// leaves through interrupted to the handler, which runs to an end with
// status failed: the workflow run ends interrupted.
func TestInterruptWait(t *testing.T) {
	h := newEventsHarness(t)
	h.put(interruptibleDef(true))
	h.start("i", "interruptible", nil)
	h.idle()

	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]string{"prepare": "ok", "w": core.PortInterrupted, "comment": "ok", "bad": ""}, h.ports("i"))
	st := h.state("i")
	require.True(t, st.Interrupted)
	require.Equal(t, true, st.Vars["commented"])
	subs, err := h.subs.Matching(h.ctx, core.Event{Type: "go"})
	require.NoError(t, err)
	require.Empty(t, subs, "unsubscribed")

	require.ErrorIs(t, h.eng.Interrupt(h.ctx, h.host, "i", nil), core.ErrWorkflowRunEnded)
	require.ErrorIs(t, h.eng.Interrupt(h.ctx, h.host, "nope", nil), core.ErrNotFound)
}

// TestInterruptWithoutRoute: interrupted not connected: the workflow run ends
// interrupted at once.
func TestInterruptWithoutRoute(t *testing.T) {
	h := newEventsHarness(t)
	h.put(interruptibleDef(false))
	h.start("i", "interruptible", nil)
	h.idle()

	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]string{"prepare": "ok", "w": core.PortInterrupted}, h.ports("i"))
}

// gate is a node that does not wait (like script or jira.comment) but
// takes a while: its node run blocks until released.
type gate struct{ entered, release chan struct{} }

func (gate) Ports(core.NodeSpec) []string                                  { return []string{"ok"} }
func (gate) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }
func (g gate) Execute(context.Context, core.ExecContext, core.NodeSpec) (core.Outcome, error) {
	g.entered <- struct{}{}
	<-g.release
	return core.Outcome{Port: "ok", Output: map[string]any{"did": "it"}, Vars: map[string]any{"gated": true}}, nil
}

// TestInterruptShortNode: a node that does not wait finishes its work
// (output, vars), then the engine follows interrupted instead of its port.
func TestInterruptShortNode(t *testing.T) {
	h := newEventsHarness(t)
	g := gate{entered: make(chan struct{}), release: make(chan struct{})}
	require.NoError(t, h.types.Register("gate", g))
	h.put(def("short",
		n("g", "gate", on("ok", "done", core.PortInterrupted, "comment"), nil),
		script("comment", `return { port: "ok" }`, on("ok", "done", "failed", "done")),
		end("done")))
	h.start("i", "short", nil)
	<-g.entered

	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	close(g.release)
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]string{"g": core.PortInterrupted, "comment": "ok", "done": ""}, h.ports("i"))
	st := h.state("i")
	require.Equal(t, true, st.Vars["gated"])
	require.Equal(t, "it", st.Outputs["g"]["did"])
}

// handlerChild waits for go; interrupted, its handler waits for cleaned
// (it may take as long as it needs), then ends.
func handlerChild() core.Workflow {
	return def("child",
		n("w", "wait", on("go", "done", core.PortInterrupted, "cleanup"), map[string]any{"event": []any{map[string]any{"type": "go"}}}),
		n("cleanup", "wait", on("cleaned", "done"), map[string]any{"event": []any{map[string]any{"type": "cleaned"}}}),
		end("done"))
}

// TestInterruptMapParent: interrupting a parent interrupts its running
// map children, each through its own handler; the map starts no more
// items and waits until they all ended, then leaves through interrupted.
func TestInterruptMapParent(t *testing.T) {
	h := newEventsHarness(t)
	parent := mapParent(map[string]any{"concurrency": map[string]any{"total": 2.0}}, `[{ id: "a" }, { id: "b" }, { id: "c" }]`)
	parent.Nodes[1].On[core.PortInterrupted] = "notify"
	parent.Nodes = append(parent.Nodes, script("notify", `return { port: "ok" }`, on("ok", "done", "failed", "bad")))
	h.put(handlerChild(), parent)
	h.start("p", "parent", nil)
	h.idle()

	cause := &core.InterruptCause{Type: "github.issue_closed", Subject: "o/r#1", DedupeKey: "k", Actor: "alice"}
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "p", cause))
	h.idle()
	require.Equal(t, cause, h.state("p/fan/a").InterruptedBy, "children get the cause")
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/fan/a": core.WorkflowRunRunning, "p/fan/b": core.WorkflowRunRunning}, h.children("p"))
	require.Equal(t, core.NodeRunRunning, h.nodeRuns("p/fan/a")["cleanup"], "a's handler runs")
	require.Equal(t, core.WorkflowRunRunning, h.status("p"), "the map waits for its children")
	require.Equal(t, core.NodeRunRunning, h.nodeRuns("p")["fan"])

	h.event("p/fan/a", "cleanup", 1, core.Event{Type: "cleaned"})
	h.idle()
	require.Equal(t, core.WorkflowRunRunning, h.status("p"), "b still cleans up")
	h.event("p/fan/b", "cleanup", 1, core.Event{Type: "cleaned"})
	inst := h.wait("p")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/fan/a": core.WorkflowRunInterrupted, "p/fan/b": core.WorkflowRunInterrupted}, h.children("p"), "c never started")
	require.Equal(t, core.PortInterrupted, h.ports("p")["fan"])
	require.Equal(t, cause, h.state("p").InterruptedBy)
	require.Equal(t, "ok", h.ports("p")["notify"])
	out := h.state("p").Outputs["fan"]
	require.Equal(t, []any{"a", "b"}, out["failed"])
	require.Equal(t, []any{"c"}, out["blocked"])
}

// TestInterruptMapChild: an interrupted child is a failed item for a
// parent that is not interrupted itself.
func TestInterruptMapChild(t *testing.T) {
	h := newEventsHarness(t)
	h.put(handlerChild(), mapParent(nil, `[{ id: "a" }, { id: "b" }]`))
	h.start("p", "parent", nil)
	h.idle()
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "p/fan/b", nil))
	h.idle()
	h.event("p/fan/b", "cleanup", 1, core.Event{Type: "cleaned"})
	h.event("p/fan/a", "w", 1, core.Event{Type: "go"})
	inst := h.wait("p")
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Equal(t, "failed", h.state("p").Ports["fan"])
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/fan/a": core.WorkflowRunSuccess, "p/fan/b": core.WorkflowRunInterrupted}, h.children("p"))
}

// handlerDef: interrupted, the workflow run waits for cleaned in its handler.
func handlerDef() core.Workflow {
	d := handlerChild()
	d.Name, d.Hash = "handler", "hash-handler"
	return d
}

// TestInterruptTwice: an interrupt while the handler runs does nothing:
// no message, the handler's wait is not cut short.
func TestInterruptTwice(t *testing.T) {
	h := newEventsHarness(t)
	h.put(handlerDef())
	h.start("i", "handler", nil)
	h.idle()
	first := &core.InterruptCause{Type: "github.issue_closed", Subject: "o/r#1"}
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", first))
	h.idle()
	require.Equal(t, first, h.state("i").InterruptedBy)
	require.Equal(t, core.NodeRunRunning, h.nodeRuns("i")["cleanup"])
	journal := h.host.Journal("i")

	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", &core.InterruptCause{Type: "other"}))
	h.idle()
	require.Equal(t, first, h.state("i").InterruptedBy, "the first cause stays")
	require.Equal(t, 0, h.host.Pending("i", core.TopicInterrupt))
	require.Equal(t, journal, h.host.Journal("i"), "the handler still waits")
	h.event("i", "cleanup", 1, core.Event{Type: "cleaned"})
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]string{"w": core.PortInterrupted, "cleanup": "cleaned", "done": ""}, h.ports("i"))
}

// TestTerminateDuringInterruptHandler: terminate works while the handler
// runs.
func TestTerminateDuringInterruptHandler(t *testing.T) {
	h := newEventsHarness(t)
	h.put(handlerDef())
	h.start("i", "handler", nil)
	h.idle()
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	h.idle()
	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "i"))
	require.Equal(t, core.WorkflowRunTerminated, h.status("i"))
	require.Equal(t, core.NodeRunTerminated, h.nodeRuns("i")["cleanup"])
}

// TestInterruptPendingAcrossRestart: the interrupt reaches a workflow run
// while the CP is down (no execution); after the restart the replayed
// wait gets the cancellation and the workflow run follows interrupted.
func TestInterruptPendingAcrossRestart(t *testing.T) {
	h := newEventsHarness(t)
	h.put(handlerDef())
	h.start("i", "handler", nil)
	h.idle()
	h.host.Crash()
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	require.Equal(t, 1, h.host.Pending("i", core.TopicInterrupt))

	require.NoError(t, h.host.Launch(h.ctx))
	h.idle()
	require.Equal(t, core.NodeRunRunning, h.nodeRuns("i")["cleanup"])
	require.True(t, h.state("i").Interrupted)
	h.event("i", "cleanup", 1, core.Event{Type: "cleaned"})
	require.Equal(t, core.WorkflowRunInterrupted, h.wait("i").Status)
}

// TestInterruptHandlerAcrossRestart: a restart while the handler runs
// replays the taken interrupt: the handler goes on (it is not
// interrupted again) and the workflow run ends interrupted.
func TestInterruptHandlerAcrossRestart(t *testing.T) {
	h := newEventsHarness(t)
	h.put(handlerDef())
	h.start("i", "handler", nil)
	h.idle()
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "i", nil))
	h.idle()
	journal := h.host.Journal("i")

	h.host.Crash()
	require.NoError(t, h.host.Launch(h.ctx))
	h.idle()
	require.Equal(t, journal, h.host.Journal("i"), "replayed, waiting in the handler")
	h.event("i", "cleanup", 1, core.Event{Type: "cleaned"})
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	require.Equal(t, map[string]string{"w": core.PortInterrupted, "cleanup": "cleaned", "done": ""}, h.ports("i"))
}

// TestWaitSetVars: the set of the taken entry of a wait is merged into vars.
func TestWaitSetVars(t *testing.T) {
	h := newEventsHarness(t)
	h.put(def("wf",
		n("w", "wait", on("go", "done", "other", "done"), map[string]any{"event": []any{
			map[string]any{"type": "go", "set": map[string]any{"got": "{{event.type}}"}},
			map[string]any{"type": "other", "set": map[string]any{"wrong": "1"}},
		}}),
		end("done")))
	h.start("s", "wf", nil)
	h.idle()
	h.event("s", "w", 1, core.Event{Type: "go"})
	h.wait("s")
	require.Equal(t, map[string]any{"got": "go"}, h.state("s").Vars)
}
