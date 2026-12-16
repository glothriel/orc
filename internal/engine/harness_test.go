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
	"orc/internal/nodes"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
	"orc/internal/wftest"
)

// harness wires the engine with real node types, the goja evaluator, the
// in-memory durable host and in-memory stores.
type harness struct {
	t     *testing.T
	ctx   context.Context //nolint:containedctx // test lifetime
	clock *sysmem.Clock
	defs  *storemem.Workflows
	inst  *storemem.WorkflowRuns
	runs  *storemem.NodeRuns
	maps  *storemem.Maps
	host  *durablemem.Host
	types *core.Registry[core.NodeType]
	eng   *engine.Engine
	env   *wftest.Env
	// cancelled records the IDs given to JobDispatcher.Cancel and
	// EventWaiter.Cancel.
	cancelled *cancelled
}

type option func(*engine.Deps)

func newHarness(t *testing.T, opts ...option) *harness {
	t.Helper()
	h := &harness{t: t, ctx: context.Background(), cancelled: &cancelled{}}
	env, err := wftest.NewEnv(wftest.EnvOptions{
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Types: func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
			h.types = core.NewRegistry[core.NodeType]()
			for name, typ := range map[string]core.NodeType{
				"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(), "map": nodes.NewMap(maps, defs), "async": nodes.NewAsync(defs, h.types),
			} {
				if err := h.types.Register(name, typ); err != nil {
					return nil, err //nolint:wrapcheck // test wiring
				}
			}
			return h.types, nil
		},
		Override: func(d *engine.Deps) {
			d.Jobs, d.Events = jobs{h.cancelled}, waiter{h.cancelled}
			for _, o := range opts {
				o(d)
			}
		},
	})
	require.NoError(t, err)
	h.env = env
	h.clock, h.defs, h.inst, h.runs, h.maps, h.host, h.eng = env.Clock, env.Defs, env.Runs, env.NodeRuns, env.Maps, env.Host, env.Engine
	t.Cleanup(func() { _ = env.Close() })
	return h
}

func (h *harness) put(defs ...core.Workflow) {
	for _, d := range defs {
		require.NoError(h.t, h.defs.Put(h.ctx, d))
	}
}

func (h *harness) start(id, defName string, input map[string]any) {
	h.t.Helper()
	def, err := h.defs.Latest(h.ctx, defName)
	require.NoError(h.t, err)
	require.NoError(h.t, h.host.Start(h.ctx, core.RunInput{WorkflowRunID: id, WorkflowHash: def.Hash, Input: input, Subject: "jira:ABC-1"}))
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

func (h *harness) event(workflowRunID, node string, number int, ev core.Event) {
	h.t.Helper()
	sub := fmt.Sprintf("%s/%s/%d", workflowRunID, node, number)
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

// jobs is a core.JobDispatcher without workers: it only records Cancel.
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

// ---- workflow builders ---------------------------------------------

func def(name string, nodes ...core.NodeSpec) core.Workflow {
	return core.Workflow{Name: name, Hash: "hash-" + name, Version: 1, Nodes: nodes}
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
