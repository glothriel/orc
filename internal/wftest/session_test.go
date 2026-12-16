package wftest_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/wftest"
)

// sideEffect is a node type that is not hermetic and counts real executions.
type sideEffect struct{ ran *atomic.Int32 }

func (sideEffect) Ports(core.NodeSpec) []string { return []string{"ok", "failed"} }

func (sideEffect) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }

func (s sideEffect) Execute(context.Context, core.ExecContext, core.NodeSpec) (core.Outcome, error) {
	s.ran.Add(1)
	return core.Outcome{Port: "ok"}, nil
}

func types(ran *atomic.Int32) wftest.TypesFactory {
	return func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
		reg := core.NewRegistry[core.NodeType]()
		for name, typ := range map[string]core.NodeType{
			"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(), "map": nodes.NewMap(maps, defs), "async": nodes.NewAsync(defs, reg),
			"shell": nodes.NewShell(), "deploy": sideEffect{ran},
		} {
			if err := reg.Register(name, typ); err != nil {
				return nil, err
			}
		}
		return reg, nil
	}
}

func wf(name string, nodes ...core.NodeSpec) core.Workflow {
	return core.Workflow{Name: name, Version: 1, Nodes: nodes}
}

func node(id, typ string, on map[string]string, attrs map[string]any) core.NodeSpec {
	if attrs == nil {
		attrs = map[string]any{}
	}
	return core.NodeSpec{ID: id, Type: typ, On: on, Attrs: attrs}
}

func ports(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func endNode(id string) core.NodeSpec { return node(id, "end", nil, nil) }

func waitNode(id string, attrs map[string]any, on map[string]string) core.NodeSpec {
	attrs["event"] = []any{map[string]any{"type": "go"}}
	return node(id, "wait", on, attrs)
}

func path(r wftest.RunResult) []string {
	var out []string
	for _, nr := range r.NodeRuns {
		out = append(out, nr.Node)
	}
	return out
}

func start(t *testing.T, spec wftest.Spec) (*wftest.Session, wftest.Result) {
	t.Helper()
	if spec.Types == nil {
		spec.Types = types(&atomic.Int32{})
	}
	s, err := wftest.Start(context.Background(), spec)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s, result(t, s)
}

func result(t *testing.T, s *wftest.Session) wftest.Result {
	t.Helper()
	r, err := s.Result()
	require.NoError(t, err)
	return r
}

func TestRealNodesRunInOrder(t *testing.T) {
	_, r := start(t, wftest.Spec{
		Workflow: "w", Input: map[string]any{"n": 2.0},
		Workflows: []core.Workflow{wf("w",
			node("a", "script", ports("ok", "b"), map[string]any{"code": `return { port: "ok", vars: { x: input.n * 2 } }`}),
			node("b", "script", ports("ok", "done"), map[string]any{"code": `return { port: "ok", output: { v: vars.x } }`}),
			endNode("done"))},
	})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"a", "b", "done"}, path(r.RunResult))
	require.Equal(t, 4.0, r.Vars["x"])
	require.Equal(t, "ok", r.NodeRuns[0].Port)
	require.Equal(t, map[string]any{"v": 4.0}, r.NodeRuns[1].Output["output"])
	require.Contains(t, r.NodeRuns[0].Params, "code")
}

func TestNodeFakeKeepsPorts(t *testing.T) {
	flow := wf("w", node("d", "deploy", ports("ok", "done", "failed", "bad"), nil), endNode("done"), endNode("bad"))
	var ran atomic.Int32
	_, r := start(t, wftest.Spec{Types: types(&ran), Workflow: "w", Workflows: []core.Workflow{flow},
		Fakes: []wftest.Fake{wftest.NodeFake{Node: "d", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok", Output: map[string]any{"k": 1.0}})}}})
	require.NoError(t, r.Err())
	require.Equal(t, []string{"d", "done"}, path(r.RunResult))
	require.Equal(t, map[string]any{"k": 1.0}, r.NodeRuns[0].Output)
	require.Zero(t, ran.Load())
	require.Len(t, r.Calls["d"], 1)

	_, r = start(t, wftest.Spec{Types: types(&ran), Workflow: "w", Workflows: []core.Workflow{flow},
		Fakes: []wftest.Fake{wftest.NodeFake{Node: "d", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "merged"})}}})
	require.ErrorContains(t, r.Err(), `took port "merged"`)
	require.ErrorContains(t, r.Err(), "ok, failed")
	require.Zero(t, ran.Load())
}

func TestNodeFakeFail(t *testing.T) {
	flow := wf("w", node("d", "deploy", ports("ok", "done", "failed", "bad"), nil), endNode("done"), endNode("bad"))
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{flow},
		Fakes: []wftest.Fake{wftest.NodeFake{Type: "deploy", Behavior: wftest.NodeLiteral(wftest.NodeResult{Fail: "boom"})}}})
	require.Equal(t, []string{"d", "bad"}, path(r.RunResult))
	require.Equal(t, "boom", r.NodeRuns[0].Output["error"])
}

func TestNodeIDWinsOverType(t *testing.T) {
	flow := wf("w", node("d", "deploy", ports("ok", "e", "failed", "e"), nil), node("e", "deploy", ports("ok", "done", "failed", "done"), nil), endNode("done"))
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{flow}, Fakes: []wftest.Fake{
		wftest.NodeFake{Type: "deploy", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok", Output: map[string]any{"by": "type"}})},
		wftest.NodeFake{Node: "d", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok", Output: map[string]any{"by": "id"}})},
	}})
	require.NoError(t, r.Err())
	require.Equal(t, "id", r.NodeRuns[0].Output["by"])
	require.Equal(t, "type", r.NodeRuns[1].Output["by"])
}

func TestUnfakedNodeFails(t *testing.T) {
	var ran atomic.Int32
	flow := wf("w", node("deploy", "deploy", ports("ok", "done"), nil), endNode("done"))
	_, r := start(t, wftest.Spec{Types: types(&ran), Workflow: "w", Workflows: []core.Workflow{flow}})
	require.EqualError(t, r.Err(), "no fake for node deploy (deploy)")
	require.Zero(t, ran.Load())
}

func TestFakeOfUnknownNodeOrType(t *testing.T) {
	flow := wf("w", endNode("done"))
	for _, f := range []wftest.Fake{
		wftest.NodeFake{Node: "nope", Behavior: wftest.NodeLiteral(wftest.NodeResult{})},
		wftest.NodeFake{Type: "nope", Behavior: wftest.NodeLiteral(wftest.NodeResult{})},
		wftest.EmitRule{After: "nope#1"},
	} {
		_, err := wftest.Start(context.Background(), wftest.Spec{Types: types(&atomic.Int32{}), Workflow: "w", Workflows: []core.Workflow{flow}, Fakes: []wftest.Fake{f}})
		require.ErrorContains(t, err, "nope")
	}
}

func TestJobFakeRunsTheRealShell(t *testing.T) {
	flow := wf("w",
		node("lint", "shell", ports("pass", "done", "fail", "lint", "failed", "bad"), map[string]any{"cmd": "make {{input.target}}"}),
		endNode("done"), endNode("bad"))
	flow.Nodes[0].On["fail"] = "lint"
	flow.Workspace = map[string]any{"repo": "o/r", "branch": "b"}
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{flow}, Input: map[string]any{"target": "lint"},
		Fakes: []wftest.Fake{wftest.JobFake{Type: "shell", Behavior: wftest.JobSequence(wftest.JobResult{Port: "fail"}, wftest.JobResult{Port: "pass"})}}})
	require.NoError(t, r.Err())
	require.Equal(t, []string{"lint", "lint", "done"}, path(r.RunResult))
	require.Len(t, r.Calls["lint"], 2)
	require.Equal(t, "shell", r.Calls["lint"][0].Kind)
	require.Equal(t, "make lint", r.Calls["lint"][0].Params["cmd"])
	require.Equal(t, 2, r.Calls["lint"][1].Number)
}

func TestNodeSequenceRepeatsTheLast(t *testing.T) {
	b := wftest.NodeSequence(wftest.NodeResult{Port: "a"}, wftest.NodeResult{Port: "b"})
	require.Equal(t, "a", b(wftest.Call{Number: 1}).Port)
	require.Equal(t, "b", b(wftest.Call{Number: 2}).Port)
	require.Equal(t, "b", b(wftest.Call{Number: 9}).Port)
}

func waitFlow() core.Workflow {
	return wf("w", node("d", "deploy", ports("ok", "w", "failed", "w"), nil),
		waitNode("w", map[string]any{"timeout": "10m"}, ports("go", "done", "timeout", "late")),
		endNode("done"), node("late", "end", nil, map[string]any{"status": "failed"}))
}

func deployOK() wftest.Fake {
	return wftest.NodeFake{Node: "d", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok"})}
}

func TestEventAtStart(t *testing.T) {
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{deployOK()},
		Events: []core.Event{{Type: "go"}}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"d", "w", "done"}, path(r.RunResult))
}

func TestAfterRuleEmits(t *testing.T) {
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{
		deployOK(), wftest.EmitRule{After: "d#1", Event: core.Event{Type: "go"}}}})
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Len(t, r.Emitted, 1)
	require.Equal(t, "go", r.Emitted[0].Type)
}

func TestNodeFakeEmit(t *testing.T) {
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{
		wftest.NodeFake{Node: "d", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok", Emit: []core.Event{{Type: "go"}}})}}})
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
}

func TestWhenWaitingRule(t *testing.T) {
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{
		deployOK(), wftest.EmitRule{WhenWaiting: "w#1", Event: core.Event{Type: "go"}}}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"d", "w", "done"}, path(r.RunResult))
}

func TestStalledThenEmitAndAdvance(t *testing.T) {
	s, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{deployOK()}})
	require.Equal(t, core.WorkflowRunRunning, r.Status)
	require.NotNil(t, r.Stalled)
	require.Equal(t, "w", r.Stalled.Node)
	require.Equal(t, 1, r.Stalled.Number)
	require.Equal(t, []string{"go"}, r.Stalled.Events)

	require.NoError(t, s.Advance(9*time.Minute))
	require.Equal(t, core.WorkflowRunRunning, result(t, s).Status)
	require.NoError(t, s.Advance(2*time.Minute))
	r = result(t, s)
	require.Equal(t, core.WorkflowRunFailed, r.Status)
	require.Equal(t, []string{"d", "w", "late"}, path(r.RunResult))
	require.Equal(t, "timeout", r.NodeRuns[1].Port)
	require.Nil(t, r.Stalled)

	s2, _ := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{waitFlow()}, Fakes: []wftest.Fake{deployOK()}})
	require.NoError(t, s2.Emit(core.Event{Type: "go"}))
	require.Equal(t, core.WorkflowRunSuccess, result(t, s2).Status)
}

func TestStalledWithoutTimeout(t *testing.T) {
	flow := wf("w", waitNode("w", map[string]any{}, ports("go", "done")), endNode("done"))
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{flow}})
	require.Equal(t, "w", r.Stalled.Node)
}

func TestStepLimit(t *testing.T) {
	flow := wf("w", node("spin", "script", ports("again", "spin"), map[string]any{"code": `return { port: "again" }`}))
	_, r := start(t, wftest.Spec{Workflow: "w", Workflows: []core.Workflow{flow}, MaxSteps: 5})
	require.Equal(t, core.WorkflowRunFailed, r.Status)
	require.Equal(t, "spin", r.StepLimit)
	require.ErrorContains(t, r.Err(), "step limit")
	require.ErrorContains(t, r.Err(), "spin")
}

func TestMapChildWorkflowRuns(t *testing.T) {
	child := wf("child",
		node("c", "deploy", ports("ok", "done", "failed", "done"), nil),
		endNode("done"))
	parent := wf("parent",
		node("prep", "script", ports("ok", "fan"), map[string]any{"code": `return { port: "ok", vars: { tasks: [{ id: "a" }, { id: "b" }] } }`}),
		node("fan", "map", ports("done", "end", "failed", "end", "invalid", "end"), map[string]any{
			"items": "{{vars.tasks}}", "key": "{{item.id}}", "run": "child", "with": map[string]any{"key": "{{item.id}}"}}),
		endNode("end"))
	_, r := start(t, wftest.Spec{Workflow: "parent", Workflows: []core.Workflow{parent, child}, Fakes: []wftest.Fake{
		wftest.NodeFake{Type: "deploy", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok"})}}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"prep", "fan", "end"}, path(r.RunResult))
	require.Len(t, r.Children, 2)
	for _, c := range r.Children {
		require.Equal(t, core.WorkflowRunSuccess, c.Status)
		require.Equal(t, []string{"c", "done"}, path(c))
	}
	require.Len(t, r.Calls["c"], 2)
}

func TestUnknownWorkflow(t *testing.T) {
	_, err := wftest.Start(context.Background(), wftest.Spec{Types: types(&atomic.Int32{}), Workflow: "nope"})
	require.Error(t, err)
	require.False(t, errors.Is(err, context.DeadlineExceeded))
}

type testContract struct{}

func (testContract) Render([]string) (string, error) { return "CONTRACT", nil }

func agentTypes(ran *atomic.Int32) wftest.TypesFactory {
	base := types(ran)
	return func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
		reg, err := base(maps, defs)
		if err != nil {
			return nil, err
		}
		r := reg.(*core.Registry[core.NodeType])
		return r, r.Register("agent", nodes.NewAgent(testContract{}, ""))
	}
}

func agentFlow(a, b string) core.Workflow {
	return wf("w",
		node("a", "agent", ports("done", "b", "failed", "bad"), map[string]any{"prompt": "first"}),
		node("b", "agent", ports("done", "ok", "failed", "bad"), map[string]any{"prompt": "second {{input.x}}", "session": "continue(" + b + ")"}),
		endNode("ok"), node("bad", "end", nil, map[string]any{"status": "failed"}))
}

func startAgents(t *testing.T, flow core.Workflow, fakes ...wftest.Fake) wftest.Result {
	t.Helper()
	flow.Workspace = map[string]any{"repo": "o/r", "branch": "b"}
	_, r := start(t, wftest.Spec{Types: agentTypes(&atomic.Int32{}), Workflow: "w", Workflows: []core.Workflow{flow},
		Input: map[string]any{"x": "y"}, Fakes: fakes})
	return r
}

func TestFakedAgentJobCanBeContinued(t *testing.T) {
	r := startAgents(t, agentFlow("a", "a"), wftest.JobFake{Node: "a", Behavior: wftest.JobLiteral(wftest.JobResult{})},
		wftest.JobFake{Node: "b", Behavior: wftest.JobLiteral(wftest.JobResult{})})
	require.NoError(t, r.Err())
	require.Equal(t, []string{"a", "b", "ok"}, path(r.RunResult))
	require.Len(t, r.Calls["b"], 1)
	require.Equal(t, "fake-session-a-1", r.Calls["b"][0].Params["session_id"])
	require.Equal(t, "fake-worker", r.Calls["b"][0].Params["worker"])
	require.Equal(t, "second y", r.Calls["b"][0].Params["prompt_parts"].(map[string]any)["node"])
}

func TestFakedAgentJobSessionOverride(t *testing.T) {
	r := startAgents(t, agentFlow("a", "a"),
		wftest.JobFake{Node: "a", Behavior: wftest.JobLiteral(wftest.JobResult{Output: map[string]any{"session_id": "mine"}})},
		wftest.JobFake{Node: "b", Behavior: wftest.JobLiteral(wftest.JobResult{})})
	require.NoError(t, r.Err())
	require.Equal(t, "mine", r.Calls["b"][0].Params["session_id"])
}

func TestContinueAfterNodeFakeFailsWithAffinityLost(t *testing.T) {
	r := startAgents(t, agentFlow("a", "a"), wftest.NodeFake{Node: "a", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "done"})},
		wftest.JobFake{Node: "b", Behavior: wftest.JobLiteral(wftest.JobResult{})})
	require.EqualValues(t, "failed", r.Status)
	require.Contains(t, r.NodeRuns[1].Error, "no session or worker to continue")
	require.Empty(t, r.Calls["b"])
}

func TestContinueBeforeTheNodeRanFailsWithAffinityLost(t *testing.T) {
	r := startAgents(t, agentFlow("a", "b"), wftest.JobFake{Node: "a", Behavior: wftest.JobLiteral(wftest.JobResult{})},
		wftest.JobFake{Node: "b", Behavior: wftest.JobLiteral(wftest.JobResult{})})
	require.EqualValues(t, "failed", r.Status)
	require.Empty(t, r.Calls["b"])
}

func TestAsyncRunChildFinishedEvent(t *testing.T) {
	child := wf("child",
		node("c", "deploy", ports("ok", "done", "failed", "done"), nil),
		endNode("done"))
	parent := wf("parent",
		node("bg", "async", ports("started", "got", "failed", "end"), map[string]any{"run": "child"}),
		node("got", "wait", ports(core.EventAsyncFinished, "end", "timeout", "end"), map[string]any{
			"timeout": "1h", "event": []any{map[string]any{"type": core.EventAsyncFinished, "match": map[string]any{"node": "bg"}}}}),
		endNode("end"))
	_, r := start(t, wftest.Spec{Workflow: "parent", Workflows: []core.Workflow{parent, child}, Fakes: []wftest.Fake{
		wftest.NodeFake{Type: "deploy", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok"})}}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"bg", "got", "end"}, path(r.RunResult))
	require.Len(t, r.Children, 1)
	require.Equal(t, core.WorkflowRunSuccess, r.Children[0].Status)
}

// TestAsyncParentEndsTerminatesChild: the child waits for an event that never
// comes; the parent goes on and ends, which terminates the child.
func TestAsyncParentEndsTerminatesChild(t *testing.T) {
	child := wf("child",
		node("hold", "wait", ports("never", "done", "timeout", "done"), map[string]any{
			"timeout": "100h", "event": []any{map[string]any{"type": "never"}}}),
		endNode("done"))
	parent := wf("parent",
		node("bg", "async", ports("started", "end", "failed", "end"), map[string]any{"run": "child"}),
		endNode("end"))
	_, r := start(t, wftest.Spec{Workflow: "parent", Workflows: []core.Workflow{parent, child}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	// the child may not have recorded itself when the parent ended: then it was
	// cancelled before it started and has no record; none is left running
	for _, c := range r.Children {
		require.Equal(t, core.WorkflowRunTerminated, c.Status)
	}
}

// TestAsyncLoopToldApartByNodeRun: one async node started twice; each wait
// takes the event of its own node run and each event is taken once.
func TestAsyncLoopToldApartByNodeRun(t *testing.T) {
	child := wf("child",
		node("c", "deploy", ports("ok", "done", "failed", "done"), nil),
		endNode("done"))
	wait := func(id string, run int, next string) core.NodeSpec {
		return node(id, "wait", ports(core.EventAsyncFinished, next, "timeout", "end"), map[string]any{
			"timeout": "1h", "event": []any{map[string]any{"type": core.EventAsyncFinished,
				"match": map[string]any{"node": "bg", "node_run": run}}}})
	}
	parent := wf("parent",
		node("bg", "async", ports("started", "pick", "failed", "end"), map[string]any{"run": "child"}),
		node("pick", "script", ports("first", "w1", "second", "w2", "failed", "end"), map[string]any{
			"code": "const n = (vars.n || 0) + 1; return {port: n === 1 ? 'first' : 'second', vars: {n}}"}),
		wait("w1", 1, "bg"),
		wait("w2", 2, "end"),
		endNode("end"))
	_, r := start(t, wftest.Spec{Workflow: "parent", Workflows: []core.Workflow{parent, child}, Fakes: []wftest.Fake{
		wftest.NodeFake{Type: "deploy", Behavior: wftest.NodeLiteral(wftest.NodeResult{Port: "ok"})}}})
	require.NoError(t, r.Err())
	require.Equal(t, core.WorkflowRunSuccess, r.Status)
	require.Equal(t, []string{"bg", "pick", "w1", "bg", "pick", "w2", "end"}, path(r.RunResult))
	require.Len(t, r.Children, 2)
}
