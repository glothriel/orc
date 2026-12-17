package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/engine"
)

// asyncChild starts the workflow `name` as an async child of parent "p".
func (h *harness) startAsync(id, name string, mod func(*core.RunInput)) {
	h.t.Helper()
	d, err := h.defs.Latest(h.ctx, name)
	require.NoError(h.t, err)
	in := core.RunInput{
		WorkflowRunID: id, WorkflowHash: d.Hash, ParentID: "p", ParentNode: "qa", ParentNodeRun: 2, Key: "k",
		Subject: "jira:ABC-1", Async: true,
	}
	if mod != nil {
		mod(&in)
	}
	require.NoError(h.t, h.host.Start(h.ctx, in))
}

// published returns the events in the inbox, oldest first.
func (h *harness) published() []core.Event {
	h.t.Helper()
	evs, err := h.env.Inbox.Since(h.ctx, time.Time{})
	require.NoError(h.t, err)
	return evs
}

// roundTrip returns the JSON form of data, as the inbox keeps it.
func roundTrip(t *testing.T, data map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func asyncData(id string, status core.WorkflowRunStatus, output map[string]any, errMsg string) map[string]any {
	if output == nil {
		output = map[string]any{}
	}
	return map[string]any{"status": string(status), "output": output, "error": errMsg, "workflow_run_id": id, "node": "qa", "node_run": float64(2)}
}

func TestAsyncChildEndPublishesEvent(t *testing.T) {
	tests := []struct {
		name       string
		def        core.Workflow
		mod        func(*core.RunInput)
		wantStatus core.WorkflowRunStatus
		wantOutput map[string]any
		wantErr    string
	}{
		{
			"success with scope and result node",
			def("child", script("work", `return { port: "ok", output: vars.seed + "/" + nodes.before.x }`, on("ok", "done")), end("done")),
			func(in *core.RunInput) {
				in.ResultNode = "work"
				in.Scope = &core.Scope{Vars: map[string]any{"seed": "s"}, Outputs: map[string]map[string]any{"before": {"x": "y"}}}
			},
			core.WorkflowRunSuccess, map[string]any{"output": "s/y"}, "",
		},
		{
			"failed takes the error of the result node",
			def("child", endFailed("bad")),
			func(in *core.RunInput) {
				in.ResultNode = "before"
				in.Scope = &core.Scope{Outputs: map[string]map[string]any{"before": {"error": "boom"}}}
			},
			core.WorkflowRunFailed, map[string]any{"error": "boom"}, "boom",
		},
		{
			"failed without a result node",
			def("child", endFailed("bad")),
			nil, core.WorkflowRunFailed, nil, "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(tt.def)
			h.startAsync("p/qa/2", "child", tt.mod)
			inst := h.wait("p/qa/2")
			require.Equal(t, tt.wantStatus, inst.Status)
			require.True(t, inst.Async)
			require.Equal(t, 2, inst.ParentNodeRun)
			require.Empty(t, h.childMessages("p"), "no TopicChild message")
			evs := h.published()
			require.Len(t, evs, 1)
			require.Equal(t, core.EventAsyncFinished, evs[0].Type)
			require.Equal(t, "p", evs[0].WorkflowRun)
			require.Equal(t, "p/qa/2", evs[0].DedupeKey)
			require.Equal(t, tt.wantErr, inst.Error)
			if tt.wantOutput != nil {
				require.Equal(t, tt.wantOutput, inst.Output)
			}
			require.Equal(t, asyncData("p/qa/2", tt.wantStatus, inst.Output, tt.wantErr), roundTrip(t, evs[0].Data))
		})
	}
}

func TestAsyncChildInterrupted(t *testing.T) {
	h := newEventsHarness(t)
	h.put(interruptibleDef(false))
	h.startAsync("p/qa/2", "interruptible", nil)
	h.idle()
	require.NoError(t, h.eng.Interrupt(h.ctx, h.host, "p/qa/2", nil))
	inst := h.wait("p/qa/2")
	require.Equal(t, core.WorkflowRunInterrupted, inst.Status)
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, "interrupted", evs[0].Data["status"])
}

func TestAsyncChildTerminatedFromOutside(t *testing.T) {
	h := newHarness(t)
	h.put(waitingChild())
	h.startAsync("p/qa/2", "child", nil)
	h.idle()
	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "p/qa/2"))
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, asyncData("p/qa/2", core.WorkflowRunTerminated, nil, ""), roundTrip(t, evs[0].Data))
	require.Equal(t, "p", evs[0].WorkflowRun)
	require.Empty(t, h.childMessages("p"))
}

func TestAsyncParentEndsFirst(t *testing.T) {
	h := newHarness(t)
	h.put(waitingDef(), waitingChild())
	h.start("p", "waiting", nil)
	h.idle()
	h.startAsync("p/qa/2", "child", nil)
	h.idle()
	h.event("p", "w", 1, core.Event{Type: "go", Data: map[string]any{}})
	inst := h.wait("p")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/qa/2": core.WorkflowRunTerminated}, h.children("p"))
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, "terminated", evs[0].Data["status"])
}

func TestAsyncParentTerminated(t *testing.T) {
	h := newHarness(t)
	h.put(waitingDef(), waitingChild())
	h.start("p", "waiting", nil)
	h.idle()
	h.startAsync("p/qa/2", "child", nil)
	h.idle()
	require.NoError(t, h.eng.Terminate(h.ctx, h.host, "p"))
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/qa/2": core.WorkflowRunTerminated}, h.children("p"))
	require.Len(t, h.published(), 1)
	require.Empty(t, h.childMessages("p"))
}

func TestAsyncWithoutBoundHostFailsParent(t *testing.T) {
	h := newHarness(t)
	h.put(waitingDef(), waitingChild())
	h.eng.Bind(nil)
	h.start("p", "waiting", nil)
	h.idle()
	h.startAsync("p/qa/2", "child", nil)
	h.idle()
	h.event("p", "w", 1, core.Event{Type: "go", Data: map[string]any{}})
	inst := h.wait("p")
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Contains(t, inst.Error, "no workflow host bound")
}

func TestMapChildrenPublishNoEvent(t *testing.T) {
	h := newHarness(t)
	h.put(quickChild(), mapParent(nil, `[{ id: "a" }]`))
	inst := h.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Empty(t, h.published())
	require.Len(t, h.childMessages("p"), 0) // consumed by the map
	child, err := h.inst.Get(h.ctx, "p/fan/a")
	require.NoError(t, err)
	require.False(t, child.Async)
}

func TestAsyncChildRestartAndReplay(t *testing.T) {
	probe := newHarness(t)
	probe.put(waitingChild())
	probe.startAsync("p/qa/2", "child", nil)
	probe.idle()
	probe.event("p/qa/2", "w", 1, core.Event{Type: "go", Data: map[string]any{}})
	probe.wait("p/qa/2")
	journal := probe.host.Journal("p/qa/2")

	for i := range journal {
		t.Run(fmt.Sprintf("%02d %s", i, journal[i]), func(t *testing.T) {
			h := newHarness(t)
			h.put(waitingChild())
			h.event("p/qa/2", "w", 1, core.Event{Type: "go", Data: map[string]any{}})
			h.host.CrashAfter("p/qa/2", i)
			h.startAsync("p/qa/2", "child", nil)
			<-h.host.Crashed()
			require.NoError(t, h.host.Launch(h.ctx))
			inst := h.wait("p/qa/2")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			require.Len(t, h.published(), 1, "one event however often finish replays")
			require.Empty(t, h.childMessages("p"))
		})
	}
}

// cancellingPublisher cancels the context of the call while publishing.
type cancellingPublisher struct{ cancel context.CancelFunc }

func (p cancellingPublisher) Publish(ctx context.Context, _ core.Event) error {
	p.cancel()
	return fmt.Errorf("publish: %w", ctx.Err())
}

// TestAsyncPublishInterruptedIsReturned: an interruption during the publish
// is returned by Terminate, not swallowed, so that a retry publishes again.
func TestAsyncPublishInterruptedIsReturned(t *testing.T) {
	h := newHarness(t)
	h.put(waitingChild())
	h.startAsync("p/qa/2", "child", nil)
	h.idle()
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	e := engine.New(engine.Deps{
		Types: h.env.Types, Defs: h.defs, WorkflowRuns: h.inst, Reader: h.inst, NodeRuns: h.runs, Maps: h.maps,
		Jobs: h.env.Deps.Jobs, Events: h.env.Deps.Events, Clock: h.clock, Publisher: cancellingPublisher{cancel},
	})
	require.ErrorIs(t, e.Terminate(ctx, h.host, "p/qa/2"), context.Canceled)
	require.Empty(t, h.published())
}

func asyncNodeDef(name string, async core.NodeSpec) core.Workflow {
	return core.Workflow{
		Name: name, Hash: name + "-h", Vars: map[string]any{"seed": "s"}, Workspace: map[string]any{"repo": "r"},
		Nodes: []core.NodeSpec{async,
			{ID: "hold", Type: "wait", On: on("async.finished", "done", "timeout", "done"), Attrs: map[string]any{"event": []any{map[string]any{"type": core.EventAsyncFinished}}}},
			{ID: "done", Type: "end", Attrs: map[string]any{"status": "success"}}},
	}
}

// finishParent waits for the child, then releases the parent's hold: a
// parent that ends first terminates its async children.
func (h *harness) finishParent(child string) core.WorkflowRun {
	h.t.Helper()
	h.idle()
	c := h.wait(child)
	h.event("p", "hold", 1, core.Event{Type: core.EventAsyncFinished, WorkflowRun: "p"})
	h.wait("p")
	return c
}

// echoType is an inner node with fixed ports: its output is seed/input.n.
type echoType struct{}

func (echoType) Ports(core.NodeSpec) []string { return []string{"ok", "failed"} }
func (echoType) Validate(core.NodeSpec, core.ValidationContext) []core.Problem {
	return nil
}
func (echoType) Execute(_ context.Context, x core.ExecContext, _ core.NodeSpec) (core.Outcome, error) {
	vars, _ := x.Env.Scope["vars"].(map[string]any)
	in, _ := x.Env.Scope["input"].(map[string]any)
	return core.Outcome{Port: "ok", Output: map[string]any{"output": fmt.Sprint(vars["seed"], "/", in["n"])}}, nil
}

func TestAsyncNodeInline(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.types.Register("echo", echoType{}))
	h.put(asyncNodeDef("parent", core.NodeSpec{ID: "qa", Type: "async", On: on("started", "hold", "failed", "done"), Attrs: map[string]any{
		"node": map[string]any{"type": "echo"},
	}}))
	h.start("p", "parent", map[string]any{"n": "7"})
	child := h.finishParent("p/qa/1")
	require.Equal(t, core.WorkflowRunSuccess, child.Status)
	require.True(t, child.Async)
	require.True(t, child.Inline)
	require.Equal(t, "qa", child.ResultNode)
	require.Equal(t, map[string]any{"output": "s/7"}, child.Output)
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, core.EventAsyncFinished, evs[0].Type)
	require.Equal(t, "p", evs[0].WorkflowRun)
	require.Equal(t, "p/qa/1", evs[0].DedupeKey)
	require.Equal(t, map[string]any{"output": "s/7"}, roundTrip(t, evs[0].Data)["output"])
	require.Equal(t, map[string]any{"workflow_run_id": "p/qa/1"}, h.state("p").Outputs["qa"])
	st, err := h.defs.Latest(h.ctx, "parent/qa")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"repo": "r", "mode": "snapshot"}, st.Workspace)
}

func TestAsyncNodeRun(t *testing.T) {
	h := newHarness(t)
	h.put(
		core.Workflow{Name: "child", Hash: "c-h", Nodes: []core.NodeSpec{
			{ID: "w", Type: "script", On: on("ok", "done"), Attrs: map[string]any{"code": `return { port: "ok", output: input.x }`}},
			{ID: "done", Type: "end", Attrs: map[string]any{"status": "success"}},
		}},
		asyncNodeDef("parent", core.NodeSpec{ID: "bg", Type: "async", On: on("started", "hold"), Attrs: map[string]any{
			"run": "child", "with": map[string]any{"x": "{{input.n}}"},
		}}),
	)
	h.start("p", "parent", map[string]any{"n": "9"})
	child := h.finishParent("p/bg/1")
	require.True(t, child.Async)
	require.False(t, child.Inline)
	require.Empty(t, child.ResultNode)
	require.Equal(t, map[string]any{"x": "9"}, child.Input)
}

// cancelParent loops: the async node qa (cancel-in-progress) starts a child,
// then waits for "next" and starts the next one.
func cancelParent() core.Workflow {
	return def("cancelp",
		n("qa", "async", on("started", "gap", "failed", "done"), map[string]any{
			"run": "child", "concurrency": map[string]any{"max": 1, "on_limit": "cancel"},
		}),
		n("gap", "wait", on("next", "qa"), map[string]any{"event": []any{map[string]any{"type": "next"}}}),
		end("done"))
}

func TestAsyncCancelDisplacesRunningChild(t *testing.T) {
	h := newHarness(t)
	h.put(cancelParent(), waitingChild())
	h.start("p", "cancelp", nil)
	h.idle()
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/qa/1": core.WorkflowRunRunning}, h.children("p"))
	require.Empty(t, h.published(), "nothing to displace for the first child")
	h.event("p", "gap", 1, core.Event{Type: "next", Data: map[string]any{}})
	h.idle()
	require.Equal(t, map[string]core.WorkflowRunStatus{"p/qa/1": core.WorkflowRunTerminated, "p/qa/2": core.WorkflowRunRunning}, h.children("p"))
	first, err := h.inst.Get(h.ctx, "p/qa/1")
	require.NoError(t, err)
	require.Equal(t, "displaced by p/qa/2", first.Error)
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, core.EventAsyncFinished, evs[0].Type)
	require.Equal(t, "p", evs[0].WorkflowRun)
	require.Equal(t, "p/qa/1", evs[0].DedupeKey)
	data := asyncData("p/qa/1", core.WorkflowRunTerminated, nil, "displaced by p/qa/2")
	data["node_run"] = float64(1)
	require.Equal(t, data, roundTrip(t, evs[0].Data))
}

func (h *harness) parentRecord(id string) core.RunInput {
	h.t.Helper()
	now := h.clock.Now()
	require.NoError(h.t, h.inst.Create(h.ctx, core.WorkflowRun{ID: id, Status: core.WorkflowRunRunning, Subject: "jira:ABC-1", CreatedAt: now, UpdatedAt: now}))
	return core.RunInput{WorkflowRunID: id, Subject: "jira:ABC-1"}
}

func (h *harness) nodeRun(parent, node string, number int, port string, output map[string]any) {
	h.t.Helper()
	require.NoError(h.t, h.runs.Upsert(h.ctx, core.NodeRun{
		WorkflowRunID: parent, NodeID: node, Number: number, Status: core.NodeRunDone, Port: port, Output: output,
	}))
}

func TestAsyncDisplaceUnrecordedChild(t *testing.T) {
	h := newHarness(t)
	parent := h.parentRecord("p")
	h.nodeRun("p", "qa", 1, "started", map[string]any{"workflow_run_id": "p/qa/1"})
	require.NoError(t, h.eng.Displace(h.ctx, parent, "qa", 2, "p/qa/2"))
	got, err := h.inst.Get(h.ctx, "p/qa/1")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunTerminated, got.Status)
	require.Equal(t, "displaced by p/qa/2", got.Error)
	require.True(t, got.Async)
	require.Equal(t, "p", got.ParentID)
	evs := h.published()
	require.Len(t, evs, 1)
	require.Equal(t, "terminated", evs[0].Data["status"])
	require.Equal(t, "displaced by p/qa/2", evs[0].Data["error"])
	// a replay displaces nothing twice
	require.NoError(t, h.eng.Displace(h.ctx, parent, "qa", 2, "p/qa/2"))
	require.Len(t, h.published(), 1)
}

func TestAsyncDisplaceNoCandidate(t *testing.T) {
	h := newHarness(t)
	parent := h.parentRecord("p")
	h.nodeRun("p", "qa", 1, "failed", map[string]any{"error": "boom"})
	require.NoError(t, h.eng.Displace(h.ctx, parent, "qa", 2, "p/qa/2"))
	require.Empty(t, h.published())
	require.Empty(t, h.children("p"))
}

func TestAsyncDisplaceSkipsFailedNodeRuns(t *testing.T) {
	h := newHarness(t)
	parent := h.parentRecord("p")
	h.nodeRun("p", "qa", 1, "started", map[string]any{"workflow_run_id": "p/qa/1"})
	h.nodeRun("p", "qa", 2, "failed", map[string]any{"error": "boom"})
	require.NoError(t, h.eng.Displace(h.ctx, parent, "qa", 3, "p/qa/3"))
	got, err := h.inst.Get(h.ctx, "p/qa/1")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunTerminated, got.Status)
}
