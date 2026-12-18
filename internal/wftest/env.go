// Package wftest runs a workflow on the real engine with in-memory stores and
// host, a fake clock and fakes for the nodes and jobs that have side effects,
// as a session that tests continue.
package wftest

import (
	"context"
	"fmt"
	"time"

	"orc/internal/core"
	durablemem "orc/internal/durable/memory"
	"orc/internal/engine"
	"orc/internal/events"
	"orc/internal/expr"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

// TypesFactory builds the node types of a workflow run. It gets the stores
// the run uses, because the map node type captures them.
type TypesFactory func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error)

// EnvOptions configure NewEnv.
type EnvOptions struct {
	// Start is the start of the fake clock (default 2026-01-01 UTC).
	Start time.Time
	// Types builds the node types (required).
	Types TypesFactory
	// Override adjusts the engine dependencies after the defaults (the real
	// waiter, a job dispatcher without edges) are set.
	Override func(*engine.Deps)
	// MaxSteps overrides the engine's step limit when > 0.
	MaxSteps int
}

// Env is the engine assembled over in-memory parts.
type Env struct {
	Clock    *sysmem.Clock
	Defs     *storemem.Workflows
	Runs     *storemem.WorkflowRuns
	NodeRuns *storemem.NodeRuns
	Maps     *storemem.Maps
	Subs     *storemem.Subscriptions
	Inbox    *storemem.Inbox
	Host     *durablemem.Host
	Types    core.Lookup[core.NodeType]
	Engine   *engine.Engine
	Router   *events.EventRouter
	// Deps are the dependencies the engine got.
	Deps engine.Deps
}

// noJobs is the job dispatcher of an environment without edges.
type noJobs struct{}

func (noJobs) Run(context.Context, core.Durable, core.JobRequest) (core.JobResult, error) {
	return core.JobResult{}, core.ErrNotImplemented
}

func (noJobs) Cancel(context.Context, string) error { return nil }

// noTriggers lists no workflow: a workflow test starts its workflow run itself.
type noTriggers struct{}

func (noTriggers) Triggered(string) []core.Workflow { return nil }

// NewEnv assembles the engine: stores, the durable memory host, the fake
// clock, the real event waiter and router, and the engine with the deps of
// opts.Override.
func NewEnv(opts EnvOptions) (*Env, error) {
	if opts.Types == nil {
		return nil, fmt.Errorf("wftest: no node types factory")
	}
	if opts.Start.IsZero() {
		opts.Start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	e := &Env{
		Clock: sysmem.NewClock(opts.Start), Defs: storemem.NewWorkflows(), Runs: storemem.NewWorkflowRuns(),
		NodeRuns: storemem.NewNodeRuns(), Maps: storemem.NewMaps(), Subs: storemem.NewSubscriptions(), Inbox: storemem.NewInbox(),
	}
	types, err := opts.Types(e.Maps, e.Defs)
	if err != nil {
		return nil, fmt.Errorf("node types: %w", err)
	}
	e.Types = types
	var eng *engine.Engine
	e.Host = durablemem.NewHost(e.Clock, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		return eng.RunWorkflowRun(ctx, d, in)
	})
	e.Deps = engine.Deps{
		Types: types, Defs: e.Defs, WorkflowRuns: e.Runs, Reader: e.Runs, NodeRuns: e.NodeRuns, Maps: e.Maps,
		Eval: expr.New(0), Jobs: noJobs{}, Clock: e.Clock, MaxSteps: opts.MaxSteps,
		Events: events.NewWaiter(e.Subs, e.Inbox, e.Host, e.NodeRuns, e.Clock),
	}
	e.Router = events.NewRouter(events.RouterDeps{
		Subscriptions: e.Subs, Host: e.Host, Triggers: noTriggers{}, WorkflowRuns: e.Runs, Locks: e.Runs, Eval: e.Deps.Eval,
	})
	e.Deps.Publisher = events.NewReconcile(events.ReconcileDeps{Inbox: e.Inbox, Router: e.Router})
	if opts.Override != nil {
		opts.Override(&e.Deps)
	}
	eng = engine.New(e.Deps)
	eng.Bind(e.Host)
	e.Engine = eng
	return e, nil
}

// Close stops the host.
func (e *Env) Close() error { return e.Host.Close(context.Background()) }
