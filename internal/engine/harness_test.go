package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	durablemem "orc/internal/durable/memory"
	"orc/internal/engine"
	"orc/internal/expr"
	"orc/internal/nodes"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

// harness wires the engine with real node types, the goja evaluator, the
// in-memory durable host and in-memory stores.
type harness struct {
	t     *testing.T
	ctx   context.Context //nolint:containedctx // test lifetime
	clock *sysmem.Clock
	defs  *storemem.Definitions
	inst  *storemem.WorkflowRuns
	runs  *storemem.NodeRuns
	maps  *storemem.Maps
	host  *durablemem.Host
	types *core.Registry[core.NodeType]
	eng   *engine.Engine
	// cancelled records the IDs given to JobRunner.Cancel and
	// EventWaiter.Cancel.
	cancelled *cancelled
}

type option func(*engine.Deps)

func newHarness(t *testing.T, opts ...option) *harness {
	t.Helper()
	h := &harness{
		t:         t,
		ctx:       context.Background(),
		clock:     sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		defs:      storemem.NewDefinitions(),
		inst:      storemem.NewWorkflowRuns(),
		runs:      storemem.NewNodeRuns(),
		maps:      storemem.NewMaps(),
		types:     core.NewRegistry[core.NodeType](),
		cancelled: &cancelled{},
	}
	for name, typ := range map[string]core.NodeType{
		"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(),
		"map": nodes.NewMap(h.maps, h.defs),
	} {
		require.NoError(t, h.types.Register(name, typ))
	}
	deps := engine.Deps{
		Types: h.types, Defs: h.defs, WorkflowRuns: h.inst, Reader: h.inst, NodeRuns: h.runs, Maps: h.maps,
		Eval: expr.New(0), Jobs: jobs{h.cancelled}, Events: waiter{h.cancelled}, Clock: h.clock,
	}
	for _, o := range opts {
		o(&deps)
	}
	h.eng = engine.New(deps)
	h.host = durablemem.NewHost(h.clock, h.eng.RunWorkflowRun)
	t.Cleanup(func() { _ = h.host.Close(context.Background()) })
	return h
}

func (h *harness) put(defs ...core.Definition) {
	for _, d := range defs {
		require.NoError(h.t, h.defs.Put(h.ctx, d))
	}
}

func (h *harness) start(id, defName string, input map[string]any) {
	h.t.Helper()
	def, err := h.defs.Latest(h.ctx, defName)
	require.NoError(h.t, err)
	require.NoError(h.t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: id, DefinitionHash: def.Hash, Input: input, Subject: "jira:ABC-1"}))
}

func (h *harness) wait(id string) core.WorkflowRun {
	h.t.Helper()
	done, err := h.host.Done(id)
	require.NoError(h.t, err)
	<-done
	require.NoError(h.t, h.host.Result(id))
	inst, err := h.inst.Get(h.ctx, id)
	require.NoError(h.t, err)
	return inst
}

func (h *harness) run(id, defName string, input map[string]any) core.WorkflowRun {
	h.t.Helper()
	h.start(id, defName, input)
	return h.wait(id)
}

func (h *harness) state(id string) core.WorkflowRunState {
	h.t.Helper()
	st, err := h.inst.State(h.ctx, id)
	require.NoError(h.t, err)
	return st
}

func (h *harness) idle() {
	h.t.Helper()
	require.NoError(h.t, h.host.WaitIdle(h.ctx))
}

func (h *harness) event(workflowRunID, node string, visit int, ev core.Event) {
	h.t.Helper()
	sub := fmt.Sprintf("%s/%s/%d", workflowRunID, node, visit)
	require.NoError(h.t, h.host.Send(h.ctx, workflowRunID, "event:"+sub, ev))
}

func (h *harness) children(parent string) map[string]core.WorkflowRunStatus {
	h.t.Helper()
	list, err := h.inst.List(h.ctx, core.WorkflowRunFilter{ParentID: parent})
	require.NoError(h.t, err)
	out := map[string]core.WorkflowRunStatus{}
	for _, i := range list {
		out[i.ID] = i.Status
	}
	return out
}

func (h *harness) childMessages(parent string) []core.ChildResult {
	h.t.Helper()
	var out []core.ChildResult
	for _, raw := range h.host.Peek(parent, core.TopicChild) {
		var r core.ChildResult
		require.NoError(h.t, json.Unmarshal(raw, &r))
		out = append(out, r)
	}
	return out
}

// cancelled records cancelled jobs and subscriptions.
type cancelled struct {
	mu          sync.Mutex
	jobs, waits []string
}

func (c *cancelled) add(list *[]string, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*list = append(*list, id)
}

func (c *cancelled) get() (jobs, waits []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.jobs), slices.Clone(c.waits)
}

// jobs is a core.JobRunner without edges: it only records Cancel.
type jobs struct{ c *cancelled }

func (jobs) Run(context.Context, core.Durable, core.JobRequest) (core.JobResult, error) {
	return core.JobResult{}, core.ErrNotImplemented
}

func (j jobs) Cancel(_ context.Context, id string) error {
	j.c.add(&j.c.jobs, id)
	return nil
}

// waiter is a minimal durable core.EventWaiter: subscribe step, Recv on
// "event:<subscription>", unsubscribe step. Tests deliver events with
// harness.event; a message sent before the subscription is delivered too.
type waiter struct{ c *cancelled }

func (w waiter) Cancel(_ context.Context, _, id string) error {
	w.c.add(&w.c.waits, id)
	return nil
}

func (waiter) Wait(ctx context.Context, d core.Durable, req core.WaitRequest) (core.WaitResult, error) {
	noop := func(context.Context) (any, error) { return nil, nil }
	if err := d.Step(ctx, req.Prefix+"/subscribe", noop, nil); err != nil {
		return core.WaitResult{}, err
	}
	var ev core.Event
	timeout := req.Timeout
	for {
		ok, err := d.Recv(ctx, "event:"+req.SubscriptionID, timeout, &ev)
		if err != nil {
			return core.WaitResult{}, err
		}
		if ok || timeout > 0 {
			if err := d.Step(ctx, req.Prefix+"/unsubscribe", noop, nil); err != nil {
				return core.WaitResult{}, err
			}
			return core.WaitResult{Event: ev, TimedOut: !ok}, nil
		}
	}
}

// ---- definition builders ---------------------------------------------

func def(name string, nodes ...core.NodeSpec) core.Definition {
	return core.Definition{Name: name, Hash: "hash-" + name, Version: 1, Nodes: nodes}
}

func n(id, typ string, on map[string]string, attrs map[string]any) core.NodeSpec {
	if attrs == nil {
		attrs = map[string]any{}
	}
	return core.NodeSpec{ID: id, Type: typ, On: on, Attrs: attrs}
}

func script(id, code string, on map[string]string) core.NodeSpec {
	return n(id, "script", on, map[string]any{"code": code})
}

func end(id string) core.NodeSpec { return n(id, "end", nil, nil) }

func endFailed(id string) core.NodeSpec {
	return n(id, "end", nil, map[string]any{"status": "failed"})
}

func on(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}
