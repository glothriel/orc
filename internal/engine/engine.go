// Package engine is the graph interpreter: the single durable workflow
// function RunInstance, budgets, the step fuse and projections. It knows
// node types only through core.NodeType.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// DefaultMaxSteps is the node transition fuse per instance.
const DefaultMaxSteps = 1000

// PortExhausted is the port taken when a node budget is exhausted.
const PortExhausted = "exhausted"

// PortFailed is the port taken when a node fails.
const PortFailed = "failed"

// Deps are the engine dependencies.
type Deps struct {
	Types     core.Lookup[core.NodeType]
	Defs      core.DefinitionStore
	Instances core.InstanceWriter
	NodeRuns  core.NodeRunStore
	Eval      core.Evaluator
	Jobs      core.JobRunner
	Events    core.EventWaiter
	Clock     core.Clock
	Logger    *slog.Logger
	// MaxSteps overrides DefaultMaxSteps when > 0.
	MaxSteps int
}

// Engine interprets definitions.
type Engine struct {
	d Deps
}

// New returns an engine.
func New(d Deps) *Engine {
	if d.MaxSteps <= 0 {
		d.MaxSteps = DefaultMaxSteps
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Engine{d: d}
}

// run is the state of one execution of RunInstance.
type run struct {
	e   *Engine
	d   core.Durable
	in  core.RunInput
	def core.Definition
	idx map[string]core.NodeSpec
	lib []string
	st  core.InstanceState
}

// RunInstance is the durable workflow function. It returns an error only
// when the execution was interrupted (context cancelled); every other
// failure ends the instance with status failed.
func (e *Engine) RunInstance(ctx context.Context, d core.Durable, in core.RunInput) error {
	r := &run{e: e, d: d, in: in}
	def, err := e.d.Defs.Get(ctx, in.DefinitionHash)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("load definition: %w", ctx.Err())
		}
		r.def = core.Definition{Hash: in.DefinitionHash}
		return r.finish(ctx, core.InstanceFailed, fmt.Sprintf("load definition: %v", err))
	}
	r.def = def
	r.idx = make(map[string]core.NodeSpec, len(def.Nodes))
	for _, n := range def.Nodes {
		r.idx[n.ID] = n
	}
	r.lib = libSources(def)
	if len(def.Nodes) == 0 {
		return r.finish(ctx, core.InstanceFailed, "definition has no nodes")
	}
	r.st = core.InstanceState{
		InstanceID: in.InstanceID,
		Node:       def.Nodes[0].ID,
		Visits:     map[string]int{},
		Budgets:    map[string]int{},
		Vars:       copyMap(def.Vars),
		Outputs:    map[string]map[string]any{},
		Ports:      map[string]string{},
	}
	if err := r.init(ctx); err != nil {
		return r.abort(ctx, err)
	}
	return r.loop(ctx)
}

func (r *run) init(ctx context.Context) error {
	return r.d.Step(ctx, "init", func(ctx context.Context) (any, error) {
		if err := r.e.d.Instances.Create(ctx, r.instance()); err != nil {
			return nil, fmt.Errorf("create instance: %w", err)
		}
		if err := r.e.d.Instances.SaveState(ctx, r.st); err != nil {
			return nil, fmt.Errorf("save state: %w", err)
		}
		return nil, nil
	}, nil)
}

// instance is the instance record created at start.
func (r *run) instance() core.Instance {
	now := r.e.d.Clock.Now()
	return core.Instance{
		ID: r.in.InstanceID, DefinitionName: r.def.Name, DefinitionHash: r.in.DefinitionHash,
		ParentID: r.in.ParentID, ParentNode: r.in.ParentNode, Key: r.in.Key,
		Subject: r.in.Subject, Input: r.in.Input, Status: core.InstanceRunning,
		CreatedAt: now, UpdatedAt: now,
	}
}

func (r *run) loop(ctx context.Context) error {
	for {
		spec, ok := r.idx[r.st.Node]
		if !ok {
			return r.finish(ctx, core.InstanceFailed, fmt.Sprintf("unknown node %q", r.st.Node))
		}
		r.st.Steps++
		if r.st.Steps > r.e.d.MaxSteps {
			return r.finish(ctx, core.InstanceFailed, fmt.Sprintf("%v: %d node transitions", core.ErrStepLimit, r.e.d.MaxSteps))
		}
		out, err := r.visit(ctx, spec)
		if err != nil {
			return r.abort(ctx, err)
		}
		if out.Final != nil {
			return r.finish(ctx, out.Final.Status, "")
		}
		next, ok := spec.On[out.Port]
		if !ok {
			return r.finish(ctx, core.InstanceFailed, fmt.Sprintf("node %q: port %q: %v", spec.ID, out.Port, core.ErrPortNotConnected))
		}
		r.st.Node = next
	}
}

// visit executes one visit of a node; a returned error aborts the instance.
func (r *run) visit(ctx context.Context, spec core.NodeSpec) (core.Outcome, error) {
	visit := r.st.Visits[spec.ID] + 1
	r.st.Visits[spec.ID] = visit
	r.e.d.Logger.Debug("node visit", "instance", r.in.InstanceID, "node", spec.ID, "visit", visit)
	prefix := fmt.Sprintf("%s#%d", spec.ID, visit)
	nr := core.NodeRun{InstanceID: r.in.InstanceID, NodeID: spec.ID, Visit: visit, Status: core.NodeRunRunning}
	if err := r.d.Step(ctx, prefix+"/start", func(ctx context.Context) (any, error) {
		nr.StartedAt = r.e.d.Clock.Now()
		if err := r.e.d.NodeRuns.Upsert(ctx, nr); err != nil {
			return nil, fmt.Errorf("upsert node run: %w", err)
		}
		return nr.StartedAt, nil
	}, &nr.StartedAt); err != nil {
		return core.Outcome{}, err
	}
	since := r.st.LastStartedAt
	if since.IsZero() {
		since = nr.StartedAt
	}
	r.st.LastStartedAt = nr.StartedAt

	out, exhausted, err := r.execute(ctx, spec, visit, prefix, nr.StartedAt, since)
	if err != nil {
		return core.Outcome{}, err
	}
	if out.Port == "" && out.Final == nil {
		out = failed(fmt.Errorf("node %q returned no port", spec.ID))
	}
	r.st.Outputs[spec.ID] = out.Output
	r.st.Ports[spec.ID] = out.Port
	for k, v := range out.Vars {
		r.st.Vars[k] = v
	}
	if out.Event != nil {
		ev := *out.Event
		r.st.Event = &ev
		if ev.DedupeKey != "" {
			r.st.Consumed = append(r.st.Consumed, ev.DedupeKey)
		}
	}
	r.recordFailure(spec.ID, visit, out, exhausted)
	if len(spec.Set) > 0 {
		var set map[string]any
		err := r.d.Step(ctx, prefix+"/set", func(ctx context.Context) (any, error) {
			v, err := r.e.d.Eval.Render(ctx, r.env(), spec.Set)
			if err != nil {
				return nil, fmt.Errorf("render set: %w", err)
			}
			return v, nil
		}, &set)
		if err := r.check(ctx, err); err != nil {
			return core.Outcome{}, err
		}
		if err != nil {
			out = failed(err)
			r.st.Outputs[spec.ID] = out.Output
			r.st.Ports[spec.ID] = out.Port
			r.recordFailure(spec.ID, visit, out, nil)
		}
		for k, v := range set {
			r.st.Vars[k] = v
		}
	}

	nr.Port, nr.Output = out.Port, out.Output
	nr.Status = core.NodeRunDone
	if isFailure(out) || (out.Final != nil && out.Final.Status == core.InstanceFailed) {
		nr.Status = core.NodeRunFailed
	}
	if msg, ok := out.Output["error"].(string); ok {
		nr.Error = msg
	}
	if err := r.d.Step(ctx, prefix+"/done", func(ctx context.Context) (any, error) {
		nr.FinishedAt = r.e.d.Clock.Now()
		if err := r.e.d.NodeRuns.Upsert(ctx, nr); err != nil {
			return nil, fmt.Errorf("upsert node run: %w", err)
		}
		if err := r.e.d.Instances.SaveState(ctx, r.st); err != nil {
			return nil, fmt.Errorf("save state: %w", err)
		}
		return nil, nil
	}, nil); err != nil {
		return core.Outcome{}, err
	}
	return out, nil
}

// execute runs the node type; the budget is returned when it ran out.
func (r *run) execute(ctx context.Context, spec core.NodeSpec, visit int, prefix string, started, since time.Time) (core.Outcome, *core.FailureBudget, error) {
	for name, b := range r.def.Budgets {
		for _, n := range b.ResetOn {
			if n == spec.ID {
				r.st.Budgets[name] = 0
			}
		}
	}
	if spec.Budget != "" {
		b := r.def.Budgets[spec.Budget]
		if r.st.Budgets[spec.Budget] >= b.Max {
			return core.Outcome{Port: PortExhausted, Output: map[string]any{
				"error": fmt.Sprintf("%v: %s (%d/%d)", core.ErrBudgetExhausted, spec.Budget, r.st.Budgets[spec.Budget], b.Max),
			}}, &core.FailureBudget{Name: spec.Budget, Max: b.Max}, nil
		}
		r.st.Budgets[spec.Budget]++
	}
	typ, ok := r.e.d.Types.Get(spec.Type)
	if !ok {
		return failed(fmt.Errorf("unknown node type %q", spec.Type)), nil, nil
	}
	x := core.ExecContext{
		Instance: r.in, Definition: r.def, Node: spec.ID, Visit: visit, Prefix: prefix,
		StartedAt: started, EventsSince: since, Consumed: slices.Clone(r.st.Consumed), Env: r.env(),
		Durable: r.d, Jobs: r.e.d.Jobs, Events: r.e.d.Events, Eval: r.e.d.Eval,
	}
	out, err := typ.Execute(ctx, x, spec)
	if err := r.check(ctx, err); err != nil {
		return core.Outcome{}, nil, err
	}
	if err != nil {
		return failed(err), nil, nil
	}
	if out.Final == nil && out.Port != "" && !slices.Contains(typ.Ports(spec), out.Port) {
		// e.g. an edge reporting a verdict the node does not declare: a
		// node failure (on failed), not a dead instance
		return failed(fmt.Errorf("node %q: %w %q (declared: %s)", spec.ID, core.ErrUndeclaredPort, out.Port, strings.Join(typ.Ports(spec), ", "))), nil, nil
	}
	return out, nil, nil
}

// isFailure reports whether an outcome leaves through a failure port.
func isFailure(out core.Outcome) bool {
	return out.Final == nil && (out.Port == PortFailed || out.Port == PortExhausted || out.Failed)
}

// recordFailure keeps the last failed visit in the state (failure in the
// scope) and clears it when the node it names leaves through another
// port. An end node neither records nor clears.
func (r *run) recordFailure(node string, visit int, out core.Outcome, exhausted *core.FailureBudget) {
	switch {
	case isFailure(out):
		f := &core.Failure{Node: node, Visit: visit, Port: out.Port}
		if out.Port == PortExhausted {
			f.Budget = exhausted
		}
		f.Error, _ = out.Output["error"].(string)
		r.st.Failure = f
	case out.Final == nil && r.st.Failure != nil && r.st.Failure.Node == node:
		r.st.Failure = nil
	}
}

// check returns err when it must abort the instance: interruption or
// nondeterminism. Other errors are handled by the caller.
func (r *run) check(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted: %w", ctx.Err())
	}
	if errors.Is(err, core.ErrNondeterminism) {
		return err
	}
	return nil
}

// abort ends an instance after an error from a durable operation of the
// engine itself. Interruption is returned as is.
func (r *run) abort(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted: %w", ctx.Err())
	}
	r.e.d.Logger.Error("instance aborted", "instance", r.in.InstanceID, "error", err)
	return r.finish(ctx, core.InstanceFailed, err.Error())
}

type finishResult struct {
	Status core.InstanceStatus
	Output map[string]any
	Error  string
}

// finish renders the output, records the end of the instance and notifies
// the parent. It runs on every exit path.
func (r *run) finish(ctx context.Context, status core.InstanceStatus, errMsg string) error {
	res := finishResult{Status: status, Error: errMsg}
	err := r.d.Step(ctx, "finish", func(ctx context.Context) (any, error) {
		out := res
		if out.Status == core.InstanceSuccess && len(r.def.Output) > 0 {
			v, err := r.e.d.Eval.Render(ctx, r.env(), r.def.Output)
			if err != nil {
				out.Status, out.Error = core.InstanceFailed, fmt.Sprintf("render output: %v", err)
			} else if m, ok := v.(map[string]any); ok {
				out.Output = m
			}
		}
		// the instance may end before init (definition not loadable)
		if err := r.e.d.Instances.Create(ctx, r.instance()); err != nil {
			return nil, fmt.Errorf("create instance: %w", err)
		}
		end := core.InstanceEnd{Status: out.Status, Output: out.Output, Error: out.Error, At: r.e.d.Clock.Now()}
		if err := r.e.d.Instances.Finish(ctx, r.in.InstanceID, end); err != nil {
			return nil, fmt.Errorf("finish instance: %w", err)
		}
		if r.st.InstanceID != "" {
			if err := r.e.d.Instances.SaveState(ctx, r.st); err != nil {
				return nil, fmt.Errorf("save state: %w", err)
			}
		}
		return out, nil
	}, &res)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted: %w", ctx.Err())
		}
		r.e.d.Logger.Error("finish failed", "instance", r.in.InstanceID, "error", err)
		res = finishResult{Status: core.InstanceFailed, Error: fmt.Sprintf("%s; finish: %v", errMsg, err)}
	}
	if r.in.ParentID == "" {
		return nil
	}
	msg := core.ChildResult{InstanceID: r.in.InstanceID, Key: r.in.Key, Status: res.Status, Output: res.Output, Error: res.Error}
	if err := r.d.Send(ctx, r.in.ParentID, core.TopicChild, msg); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted: %w", ctx.Err())
		}
		r.e.d.Logger.Error("notify parent failed", "instance", r.in.InstanceID, "error", err)
	}
	return nil
}

// env returns the evaluation environment of the current state.
func (r *run) env() core.EvalEnv {
	nodes := make(map[string]any, len(r.st.Outputs))
	for k, v := range r.st.Outputs {
		nodes[k] = v
	}
	scope := map[string]any{"input": r.in.Input, "vars": r.st.Vars, "nodes": nodes, "event": nil, "failure": nil}
	if r.st.Event != nil {
		scope["event"] = r.st.Event
	}
	if r.st.Failure != nil {
		scope["failure"] = r.st.Failure
	}
	return core.EvalEnv{Lib: r.lib, Scope: scope}
}

func failed(err error) core.Outcome {
	return core.Outcome{Port: PortFailed, Output: map[string]any{"error": err.Error()}}
}

func libSources(def core.Definition) []string {
	var names []string
	for name := range def.Files {
		if strings.HasPrefix(name, "lib/") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = def.Files[n]
	}
	return out
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
