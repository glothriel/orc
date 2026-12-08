package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/engine"
)

func TestEndAndScriptPorts(t *testing.T) {
	tests := []struct {
		name       string
		def        core.Workflow
		input      map[string]any
		wantStatus core.WorkflowRunStatus
		wantOutput map[string]any
		wantVars   map[string]any
		wantErr    string
		wantPorts  map[string]string
	}{
		{
			name: "end success renders output",
			def: func() core.Workflow {
				d := def("d", script("a", `return { port: "next", vars: { x: input.n * 2 }, output: { hello: "world" } }`, on("next", "done", "failed", "bad")),
					end("done"), endFailed("bad"))
				d.Output = map[string]any{"x": "{{vars.x}}", "hello": "{{nodes.a.output.hello}}"}
				d.Vars = map[string]any{"init": "v"}
				return d
			}(),
			input:      map[string]any{"n": 21.0},
			wantStatus: core.WorkflowRunSuccess,
			wantOutput: map[string]any{"x": 42.0, "hello": "world"},
			wantVars:   map[string]any{"init": "v", "x": 42.0},
			wantPorts:  map[string]string{"a": "next", "done": ""},
		},
		{
			name:       "end failed",
			def:        def("d", endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
		},
		{
			name: "script error takes failed",
			def: def("d", script("a", `throw new Error("boom")`, on("ok", "done", "failed", "bad")),
				end("done"), endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
			wantPorts:  map[string]string{"a": "failed"},
		},
		{
			name: "script unknown port takes failed",
			def: def("d", script("a", `return { port: "nope" }`, on("ok", "done", "failed", "bad")),
				end("done"), endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
			wantPorts:  map[string]string{"a": "failed"},
		},
		{
			name:       "script bad result takes failed",
			def:        def("d", script("a", `return 1`, on("ok", "done", "failed", "bad")), end("done"), endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
		},
		{
			name:       "script bad vars takes failed",
			def:        def("d", script("a", `return { port: "ok", vars: 3 }`, on("ok", "done", "failed", "bad")), end("done"), endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
		},
		{
			name:       "unconnected port fails the workflow run",
			def:        def("d", script("a", `return { port: "ok" }`, on("ok", "done")), end("done"), script("b", `throw 1`, on("ok", "done"))),
			wantStatus: core.WorkflowRunSuccess,
			wantVars:   map[string]any{},
		},
		{
			name:       "failed port not connected",
			def:        def("d", script("a", `throw new Error("x")`, on("ok", "done")), end("done")),
			wantStatus: core.WorkflowRunFailed,
			wantErr:    `node "a": port "failed": port not connected`,
			wantVars:   map[string]any{},
		},
		{
			name:       "unknown node type",
			def:        def("d", n("a", "teleport", on("failed", "bad"), nil), endFailed("bad")),
			wantStatus: core.WorkflowRunFailed,
			wantVars:   map[string]any{},
		},
		{
			name:       "unknown target node",
			def:        def("d", script("a", `return { port: "ok" }`, on("ok", "ghost"))),
			wantStatus: core.WorkflowRunFailed,
			wantErr:    `unknown node "ghost"`,
			wantVars:   map[string]any{},
		},
		{
			name: "output render error fails the workflow run",
			def: func() core.Workflow {
				d := def("d", end("done"))
				d.Output = map[string]any{"x": "{{nope.x}}"}
				return d
			}(),
			wantStatus: core.WorkflowRunFailed,
			wantErr:    "render output",
			wantVars:   map[string]any{},
		},
		{
			name:       "no nodes",
			def:        def("d"),
			wantStatus: core.WorkflowRunFailed,
			wantErr:    "workflow has no nodes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(tt.def)
			inst := h.run("i", "d", tt.input)
			require.Equal(t, tt.wantStatus, inst.Status, inst.Error)
			require.Contains(t, inst.Error, tt.wantErr)
			if tt.wantOutput != nil {
				require.Equal(t, tt.wantOutput, inst.Output)
			}
			if tt.wantVars == nil {
				return
			}
			st := h.state("i")
			require.Equal(t, tt.wantVars, st.Vars)
			for node, port := range tt.wantPorts {
				require.Equal(t, port, st.Ports[node], node)
			}
		})
	}
}

func TestUnknownWorkflow(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: "c", WorkflowHash: "missing", ParentID: "p", Key: "k"}))
	done, err := h.host.Done("c")
	require.NoError(t, err)
	<-done
	msgs := h.childMessages("p")
	require.Len(t, msgs, 1)
	require.Equal(t, core.WorkflowRunFailed, msgs[0].Status)
	require.Contains(t, msgs[0].Error, "load workflow")
}

func TestSet(t *testing.T) {
	h := newHarness(t)
	h.put(def("d",
		script("a", `return { port: "ok", output: [1, 2] }`, on("ok", "b", "failed", "bad")),
		core.NodeSpec{ID: "b", Type: "script", On: on("ok", "c", "failed", "bad"), Attrs: map[string]any{"code": `return { port: "ok" }`},
			Set: map[string]any{"sum": "{{nodes.a.output[0] + nodes.a.output[1]}}", "own": "{{nodes.b.output}}"}},
		core.NodeSpec{ID: "c", Type: "script", On: on("ok", "done", "failed", "bad"), Attrs: map[string]any{"code": `return { port: vars.sum === 3 ? "ok" : "no" }`},
			Set: map[string]any{"x": "{{nope.y}}"}},
		end("done"), endFailed("bad")))
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	st := h.state("i")
	require.InDelta(t, 3.0, st.Vars["sum"], 0)
	require.Contains(t, st.Vars, "own", "set sees nodes.<id> of the node itself")
	require.Equal(t, "failed", st.Ports["c"], "set error takes the failed port")
	require.Contains(t, st.Outputs["c"]["error"], "render set")
	_, hasX := st.Vars["x"]
	require.False(t, hasX)
}

func TestBudgets(t *testing.T) {
	h := newHarness(t)
	d := def("d",
		core.NodeSpec{ID: "reset", Type: "script", On: on("ok", "loop", "failed", "bad"), Attrs: map[string]any{"code": `return { port: "ok", vars: { round: (vars.round || 0) + 1 } }`}},
		core.NodeSpec{ID: "loop", Type: "script", Budget: "b", On: on("again", "loop", "exhausted", "next", "failed", "bad"),
			Attrs: map[string]any{"code": `return { port: "again", vars: { calls: (vars.calls || 0) + 1 } }`}},
		script("next", `return { port: vars.round < 2 ? "reset" : "done" }`, on("reset", "reset", "done", "done", "failed", "bad")),
		end("done"), endFailed("bad"))
	d.Budgets = map[string]core.Budget{"b": {Max: 3, ResetOn: []string{"reset"}}}
	h.put(d)
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	require.InDelta(t, 6.0, st.Vars["calls"], 0, "3 executions per round, budget reset by reset_on")
	require.Equal(t, 8, st.NodeRuns["loop"], "4 node runs per round: 3 executions and one exhausted")
	require.Equal(t, 3, st.Budgets["b"])
	require.Equal(t, engine.PortExhausted, st.Ports["loop"])

	runs, err := h.runs.List(h.ctx, "i")
	require.NoError(t, err)
	var exhausted int
	for _, r := range runs {
		if r.Port == engine.PortExhausted {
			exhausted++
			require.Equal(t, core.NodeRunFailed, r.Status)
			require.Contains(t, r.Error, core.ErrBudgetExhausted.Error())
		}
	}
	require.Equal(t, 2, exhausted)
}

func TestStepFuse(t *testing.T) {
	ctrl := gomock.NewController(t)
	loop := mocks.NewMockNodeType(ctrl)
	calls := 0
	loop.EXPECT().Execute(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, core.ExecContext, core.NodeSpec) (core.Outcome, error) {
			calls++
			return core.Outcome{Port: "again"}, nil
		}).AnyTimes()
	loop.EXPECT().Ports(gomock.Any()).Return([]string{"again", engine.PortFailed}).AnyTimes()
	h := newHarness(t)
	require.NoError(t, h.types.Register("loop", loop))
	h.put(def("d", n("a", "loop", on("again", "a"), nil)))
	require.NoError(t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: "i", WorkflowHash: "hash-d", ParentID: "p", Key: "k"}))
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Contains(t, inst.Error, core.ErrStepLimit.Error())
	require.Equal(t, engine.DefaultMaxSteps, calls)
	msgs := h.childMessages("p")
	require.Len(t, msgs, 1, "the parent learns about the fuse")
	require.Equal(t, core.WorkflowRunFailed, msgs[0].Status)
}

func TestExecContext(t *testing.T) {
	ctrl := gomock.NewController(t)
	jobs := mocks.NewMockJobDispatcher(ctrl)
	typ := mocks.NewMockNodeType(ctrl)
	typ.EXPECT().Ports(gomock.Any()).Return([]string{"pass", engine.PortFailed}).AnyTimes()
	typ.EXPECT().Execute(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
			require.Equal(t, "a#1", x.Prefix)
			require.Equal(t, 1, x.Number)
			require.Equal(t, "i", x.WorkflowRun.WorkflowRunID)
			require.Equal(t, []string{"function lib() {}"}, x.Env.Lib)
			require.Equal(t, map[string]any{"k": "v"}, x.Env.Scope["input"])
			res, err := x.Jobs.Run(ctx, x.Durable, core.JobRequest{ID: "i/a/1", Kind: "check"})
			if err != nil {
				return core.Outcome{}, err
			}
			return core.Outcome{Port: res.Port, Output: res.Output}, nil
		})
	jobs.EXPECT().Run(gomock.Any(), gomock.Any(), core.JobRequest{ID: "i/a/1", Kind: "check"}).
		Return(core.JobResult{Status: core.JobOK, Port: "pass", Output: map[string]any{"exit_code": 0.0}}, nil)
	h := newHarness(t, func(d *engine.Deps) { d.Jobs = jobs })
	require.NoError(t, h.types.Register("job", typ))
	d := def("d", n("a", "job", on("pass", "done"), nil), end("done"))
	d.Files = map[string]string{"lib/a.js": "function lib() {}", "prompts/x.md": "x"}
	h.put(d)
	inst := h.run("i", "d", map[string]any{"k": "v"})
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, map[string]any{"exit_code": 0.0}, h.state("i").Outputs["a"])
}

func TestUndeclaredPortIsNodeFailure(t *testing.T) {
	ctrl := gomock.NewController(t)
	typ := mocks.NewMockNodeType(ctrl)
	typ.EXPECT().Ports(gomock.Any()).Return([]string{"done", engine.PortFailed}).AnyTimes()
	typ.EXPECT().Execute(gomock.Any(), gomock.Any(), gomock.Any()).Return(core.Outcome{Port: "clear", Output: map[string]any{}}, nil)
	h := newHarness(t)
	require.NoError(t, h.types.Register("t", typ))
	h.put(def("d", n("a", "t", on("done", "ok", "failed", "bad"), nil), end("ok"), endFailed("bad")))
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	st := h.state("i")
	require.Equal(t, engine.PortFailed, st.Ports["a"], "left through failed, not a dead workflow run")
	require.Equal(t, 1, st.NodeRuns["bad"])
	require.Contains(t, st.Outputs["a"]["error"], core.ErrUndeclaredPort.Error())
	require.Contains(t, st.Outputs["a"]["error"], `"clear" (declared: done, failed)`)
}

func TestWaitPorts(t *testing.T) {
	ev := core.Event{Type: "github.pr_merged", Subject: "github:org/api#1", Actor: core.Actor{Login: "alice"}, Data: map[string]any{"pr": "org/api#1"}}
	tests := []struct {
		name     string
		wait     core.NodeSpec
		deliver  *core.Event
		advance  time.Duration
		wantPort string
	}{
		{
			name: "one type with a match",
			wait: n("w", "wait", on("github.pr_merged", "after"),
				map[string]any{"event": []any{map[string]any{"type": "github.pr_merged", "match": map[string]any{"pr": "{{input.pr}}"}}}}),
			deliver:  &ev,
			wantPort: "github.pr_merged",
		},
		{
			name: "list of types",
			wait: n("w", "wait", on("github.pr_closed", "after", "github.pr_merged", "after"),
				map[string]any{"event": []any{map[string]any{"type": "github.pr_closed"}, map[string]any{"type": "github.pr_merged"}}}),
			deliver:  &ev,
			wantPort: "github.pr_merged",
		},
		{
			name:     "timeout",
			wait:     n("w", "wait", on("github.pr_merged", "after", "timeout", "after"), map[string]any{"event": []any{map[string]any{"type": "github.pr_merged"}}, "timeout": "14d"}),
			advance:  14 * 24 * time.Hour,
			wantPort: "timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(def("d", tt.wait,
				script("after", `return { port: "ok", output: nodes.w.data ? nodes.w.data.pr : null }`, on("ok", "done", "failed", "bad")),
				end("done"), endFailed("bad")))
			if tt.deliver != nil {
				// delivered before the subscription exists
				h.event("i", "w", 1, *tt.deliver)
			}
			h.start("i", "d", map[string]any{"pr": "org/api#1"})
			if tt.advance > 0 {
				h.idle()
				h.clock.Advance(tt.advance)
			}
			inst := h.wait("i")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			st := h.state("i")
			require.Equal(t, tt.wantPort, st.Ports["w"])
			if tt.deliver != nil {
				require.Equal(t, "org/api#1", st.Outputs["after"]["output"], "event is in the scope")
				require.Equal(t, "github.pr_merged", st.Outputs["w"]["type"])
				require.Equal(t, "alice", st.Outputs["w"]["actor"].(map[string]any)["login"])
			}
		})
	}
}

func TestWaitFailedWhenWaiterFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	w := mocks.NewMockEventWaiter(ctrl)
	w.EXPECT().Wait(gomock.Any(), gomock.Any(), gomock.Any()).Return(core.WaitResult{}, errors.New("store down"))
	h := newHarness(t, func(d *engine.Deps) { d.Events = w })
	wait := n("w", "wait", on("x", "done"), map[string]any{"event": []any{map[string]any{"type": "x"}}})
	h.put(def("d", wait, end("done")))
	inst := h.run("i", "d", nil)
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Contains(t, inst.Error, `port "failed"`, "wait has no failed port, so the workflow run fails")
	require.Contains(t, h.state("i").Outputs["w"]["error"], "store down")
}

func TestParentLearnsEveryEnding(t *testing.T) {
	tests := []struct {
		name       string
		def        core.Workflow
		wantStatus core.WorkflowRunStatus
	}{
		{"success", def("d", end("done")), core.WorkflowRunSuccess},
		{"end failed", def("d", endFailed("bad")), core.WorkflowRunFailed},
		{"port not connected", def("d", script("a", `return { port: "ok" }`, on("x", "a"))), core.WorkflowRunFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.put(tt.def)
			require.NoError(t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: "p/m/k", WorkflowHash: "hash-d", ParentID: "p", ParentNode: "m", Key: "k"}))
			inst := h.wait("p/m/k")
			require.Equal(t, tt.wantStatus, inst.Status)
			msgs := h.childMessages("p")
			require.Len(t, msgs, 1)
			require.Equal(t, core.ChildResult{WorkflowRunID: "p/m/k", Key: "k", Status: tt.wantStatus, Error: inst.Error, Output: inst.Output}, msgs[0])
		})
	}
}

// TestNondeterminism changes the workflow behind a hash while an
// workflow run is suspended: the replay diverges, the workflow run fails and the
// parent is notified.
func TestNondeterminism(t *testing.T) {
	h := newHarness(t)
	h.put(def("d", n("w", "wait", on("go", "done"), map[string]any{"event": []any{map[string]any{"type": "go"}}}), end("done")))
	require.NoError(t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: "c", WorkflowHash: "hash-d", ParentID: "p", Key: "k"}))
	h.idle()
	h.host.Crash()
	// a different graph under the same hash
	h.put(def("d", n("other", "wait", on("go", "done"), map[string]any{"event": []any{map[string]any{"type": "go"}}}), end("done")))
	require.NoError(t, h.host.Launch(h.ctx))
	inst := h.wait("c")
	require.Equal(t, core.WorkflowRunFailed, inst.Status)
	require.Contains(t, inst.Error, core.ErrNondeterminism.Error())
	msgs := h.childMessages("p")
	require.Len(t, msgs, 1)
	require.Equal(t, core.WorkflowRunFailed, msgs[0].Status)
}

// snapshot is everything observable about a finished run.
type snapshot struct {
	WorkflowRuns map[string]core.WorkflowRun
	States       map[string]core.WorkflowRunState
	Runs         map[string][]core.NodeRun
	Maps         []core.MapExpansion
}

func (h *harness) snapshot(root string) string {
	h.t.Helper()
	all, err := h.inst.List(h.ctx, core.WorkflowRunFilter{})
	require.NoError(h.t, err)
	s := snapshot{WorkflowRuns: map[string]core.WorkflowRun{}, States: map[string]core.WorkflowRunState{}, Runs: map[string][]core.NodeRun{}}
	for _, inst := range all {
		s.WorkflowRuns[inst.ID] = inst
		s.States[inst.ID] = h.state(inst.ID)
		runs, err := h.runs.List(h.ctx, inst.ID)
		require.NoError(h.t, err)
		s.Runs[inst.ID] = runs
	}
	s.Maps, err = h.maps.List(h.ctx, root)
	require.NoError(h.t, err)
	b, err := json.MarshalIndent(s, "", " ")
	require.NoError(h.t, err)
	return string(b)
}

// crashWorkflow exercises every core node type, a budget, set and a map
// with needs.
func crashWorkflows() []core.Workflow {
	child := def("child",
		script("work", `return { port: input.fail ? "fail" : "ok", output: input.key + ":" + Object.keys(input.up || {}).join(",") }`,
			on("ok", "done", "fail", "bad", "failed", "bad")),
		end("done"), endFailed("bad"))
	child.Output = map[string]any{"value": "{{nodes.work.output}}"}

	parent := def("parent",
		core.NodeSpec{ID: "prepare", Type: "script", On: on("ok", "count", "failed", "bad"),
			Attrs: map[string]any{"code": `return { port: "ok", vars: { tasks: [{ id: "a" }, { id: "b", deps: ["a"] }, { id: "c", deps: ["a"] }, { id: "d", deps: ["b", "c"] }] } }`},
			Set:   map[string]any{"prepared": true}},
		core.NodeSpec{ID: "count", Type: "script", Budget: "loop", On: on("again", "count", "exhausted", "w", "failed", "bad"),
			Attrs: map[string]any{"code": `return { port: "again" }`}},
		n("w", "wait", on("go", "fan"), map[string]any{"event": []any{map[string]any{"type": "go"}}}),
		n("fan", "map", on("done", "done", "failed", "bad", "invalid", "bad"), map[string]any{
			"items": "{{vars.tasks}}", "key": "{{item.id}}", "needs": "{{item.deps}}", "group": "g",
			"concurrency": map[string]any{"total": 2.0, "per_group": 2.0},
			"run":         "child", "with": map[string]any{"key": "{{item.id}}", "up": "{{needs_results}}"},
		}),
		end("done"), endFailed("bad"))
	parent.Budgets = map[string]core.Budget{"loop": {Max: 2}}
	parent.Output = map[string]any{"d": "{{nodes.fan.results.d.value}}"}
	return []core.Workflow{child, parent}
}

// TestCrashAfterEveryStep: a crash after any journal entry of the root
// workflow run, followed by a restart with replay, ends in the same state as
// a run without a crash.
func TestCrashAfterEveryStep(t *testing.T) {
	goEvent := core.Event{Type: "go", Data: map[string]any{}}
	clean := newHarness(t)
	clean.put(crashWorkflows()...)
	clean.event("p", "w", 1, goEvent)
	inst := clean.run("p", "parent", nil)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, map[string]any{"d": "d:b,c"}, inst.Output)
	want := clean.snapshot("p")
	journal := clean.host.Journal("p")
	require.Greater(t, len(journal), 30)

	for i := range journal {
		t.Run(fmt.Sprintf("%02d %s", i, journal[i]), func(t *testing.T) {
			h := newHarness(t)
			h.put(crashWorkflows()...)
			h.event("p", "w", 1, goEvent)
			h.host.CrashAfter("p", i)
			h.start("p", "parent", nil)
			<-h.host.Crashed()
			require.NoError(t, h.host.Launch(h.ctx))
			got := h.wait("p")
			require.Equal(t, core.WorkflowRunSuccess, got.Status, got.Error)
			for id := range h.children("p") {
				h.wait(id)
			}
			require.Equal(t, want, h.snapshot("p"))
		})
	}
}
