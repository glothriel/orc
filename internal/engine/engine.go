// Package engine is the graph interpreter: the single durable workflow
// function RunWorkflowRun, budgets, the step fuse and projections. It knows
// node types only through core.NodeType.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// DefaultMaxSteps is the node transition fuse per workflow run.
const DefaultMaxSteps = 1000

// PortExhausted is the port taken when a node budget is exhausted.
const PortExhausted = "exhausted"

// PortFailed is the port taken when a node fails.
const PortFailed = "failed"

// Deps are the engine dependencies.
type Deps struct {
	Types core.Lookup[core.NodeType]
	// UnknownTypeHint explains an unknown node type (optional).
	UnknownTypeHint func(nodeType string) string
	Defs            core.WorkflowStore
	WorkflowRuns    core.WorkflowRunWriter
	NodeRuns        core.NodeRunStore
	Eval            core.Evaluator
	Jobs            core.JobDispatcher
	Events          core.EventWaiter
	Clock           core.Clock
	Logger          *slog.Logger
	// MaxSteps overrides DefaultMaxSteps when > 0.
	MaxSteps int
	// Reader reads workflow runs (Terminate, Interrupt).
	Reader core.WorkflowRunReader
	// Maps settles the map items of a terminated workflow run (Terminate).
	Maps core.MapStore
	// Publisher publishes async.finished when an async child ends; without
	// one the event is not published.
	Publisher core.EventPublisher
}

// Engine interprets workflows.
type Engine struct {
	d    Deps
	host core.WorkflowControl
}

// Bind gives the engine the host that runs its workflows, which it needs to
// terminate the async children of a workflow run that ends. The host is
// built from the engine, so it is bound afterwards.
func (e *Engine) Bind(host core.WorkflowControl) { e.host = host }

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

// run is the state of one execution of RunWorkflowRun.
type run struct {
	e   *Engine
	d   core.Durable
	in  core.RunInput
	def core.Workflow
	idx map[string]core.NodeSpec
	lib []string
	st  core.WorkflowRunState
	// waited is the node of the last node run when it was a wait that
	// subscribed (Outcome.Waited): the next node run's start is the end of
	// that wait (WorkflowRunState.WaitEnded).
	waited string
	// createdAt is WorkflowRun.CreatedAt, returned by the init step.
	createdAt time.Time
}

// RunWorkflowRun is the durable workflow function. It returns an error only
// when the execution was interrupted (context cancelled); every other
// failure ends the workflow run with status failed.
func (e *Engine) RunWorkflowRun(ctx context.Context, d core.Durable, in core.RunInput) error {
	r := &run{e: e, d: d, in: in}
	def, err := e.d.Defs.Get(ctx, in.WorkflowHash)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("load workflow: %w", ctx.Err())
		}
		r.def = core.Workflow{Hash: in.WorkflowHash}
		return r.finish(ctx, core.WorkflowRunFailed, fmt.Sprintf("load workflow: %v", err))
	}
	r.def = def
	r.idx = make(map[string]core.NodeSpec, len(def.Nodes))
	for _, n := range def.Nodes {
		r.idx[n.ID] = n
	}
	r.lib = libSources(def)
	if len(def.Nodes) == 0 {
		return r.finish(ctx, core.WorkflowRunFailed, "workflow has no nodes")
	}
	r.st = core.WorkflowRunState{
		WorkflowRunID: in.WorkflowRunID,
		Node:          def.Nodes[0].ID,
		NodeRuns:      map[string]int{},
		Budgets:       map[string]int{},
		Vars:          copyMap(def.Vars),
		Outputs:       map[string]map[string]any{},
		Ports:         map[string]string{},
		WaitEnded:     map[string]time.Time{},
	}
	if in.Scope != nil {
		maps.Copy(r.st.Vars, copyMap(in.Scope.Vars))
		for k, v := range in.Scope.Outputs {
			r.st.Outputs[k] = copyMap(v)
		}
	}
	if in.TriggerKey != "" {
		// the event that started the workflow run is not one to wait for
		r.st.Consumed = []string{in.TriggerKey}
	}
	if err := r.init(ctx); err != nil {
		return r.abort(ctx, err)
	}
	return r.loop(ctx)
}

func (r *run) init(ctx context.Context) error {
	return r.d.Step(ctx, "init", func(ctx context.Context) (any, error) {
		now := r.e.d.Clock.Now()
		if err := r.e.d.WorkflowRuns.Create(ctx, r.workflowRun(now)); err != nil {
			return nil, fmt.Errorf("create workflow run: %w", err)
		}
		if err := r.e.d.WorkflowRuns.SaveState(ctx, r.st); err != nil {
			return nil, fmt.Errorf("save state: %w", err)
		}
		return now, nil
	}, &r.createdAt)
}

// workflow run is the workflow run record created at start.
func (r *run) workflowRun(now time.Time) core.WorkflowRun {
	return core.WorkflowRun{
		ID: r.in.WorkflowRunID, WorkflowName: r.def.Name, WorkflowHash: r.in.WorkflowHash,
		ParentID: r.in.ParentID, ParentNode: r.in.ParentNode, Key: r.in.Key, SandboxRunID: r.in.SandboxRunID,
		Async: r.in.Async, ParentNodeRun: r.in.ParentNodeRun, Inline: r.in.Inline, ResultNode: r.in.ResultNode,
		Subject: r.in.Subject, Input: r.in.Input, Status: core.WorkflowRunRunning,
		CreatedAt: now, UpdatedAt: now,
	}
}

func (r *run) loop(ctx context.Context) error {
	for {
		spec, ok := r.idx[r.st.Node]
		if !ok {
			return r.finish(ctx, core.WorkflowRunFailed, fmt.Sprintf("unknown node %q", r.st.Node))
		}
		r.st.Steps++
		if r.st.Steps > r.e.d.MaxSteps {
			return r.finish(ctx, core.WorkflowRunFailed, fmt.Sprintf("%v: %d node transitions", core.ErrStepLimit, r.e.d.MaxSteps))
		}
		out, err := r.runNode(ctx, spec)
		if err != nil {
			return r.abort(ctx, err)
		}
		if out.Final != nil {
			status := out.Final.Status
			if r.st.Interrupted {
				status = core.WorkflowRunInterrupted
			}
			return r.finish(ctx, status, "")
		}
		next, ok := spec.On[out.Port]
		switch {
		case !ok && out.Port == core.PortInterrupted:
			// no interrupted route: the workflow run simply ends
			return r.finish(ctx, core.WorkflowRunInterrupted, "")
		case !ok:
			return r.finish(ctx, core.WorkflowRunFailed, fmt.Sprintf("node %q: port %q: %v", spec.ID, out.Port, core.ErrPortNotConnected))
		}
		r.st.Node = next
	}
}

// runNode executes one node run of a node; a returned error aborts the workflow run.
func (r *run) runNode(ctx context.Context, spec core.NodeSpec) (core.Outcome, error) {
	number := r.st.NodeRuns[spec.ID] + 1
	r.st.NodeRuns[spec.ID] = number
	r.e.d.Logger.Debug("node run", "workflow_run", r.in.WorkflowRunID, "node", spec.ID, "number", number)
	prefix := fmt.Sprintf("%s#%d", spec.ID, number)
	nr := core.NodeRun{WorkflowRunID: r.in.WorkflowRunID, NodeID: spec.ID, Number: number, Status: core.NodeRunRunning}
	if err := r.d.Step(ctx, prefix+"/start", func(ctx context.Context) (any, error) {
		nr.StartedAt = r.e.d.Clock.Now()
		if err := r.e.d.NodeRuns.Upsert(ctx, nr); err != nil {
			return nil, fmt.Errorf("upsert node run: %w", err)
		}
		return nr.StartedAt, nil
	}, &nr.StartedAt); err != nil {
		return core.Outcome{}, err
	}
	if r.waited != "" {
		// the wait before this node run ended when this node run started
		// (journaled above)
		r.st.WaitEnded[r.waited] = nr.StartedAt
		r.waited = ""
	}
	since, ok := r.st.WaitEnded[spec.ID]
	if !ok {
		since = r.st.LastStartedAt
	}
	if since.IsZero() {
		since = nr.StartedAt
	}
	r.st.LastStartedAt = nr.StartedAt

	interrupted := r.st.Interrupted
	out, exhausted, err := r.execute(ctx, spec, number, prefix, nr.StartedAt, since)
	if err != nil {
		return core.Outcome{}, err
	}
	if out.Port == "" && out.Final == nil {
		out = failed(fmt.Errorf("node %q returned no port", spec.ID))
	}
	if out.Final == nil {
		// the node finished its work: an interrupt that came meanwhile is
		// taken now
		if _, err := r.interrupted(ctx); err != nil {
			return core.Outcome{}, err
		}
	}
	// the node run in progress when the workflow run took an interrupt leaves
	// through interrupted, whatever its own port
	cut := !interrupted && r.st.Interrupted && out.Final == nil
	if cut {
		out.Port = core.PortInterrupted
	}
	r.st.Outputs[spec.ID] = out.Output
	r.st.Ports[spec.ID] = out.Port
	for k, v := range out.Vars {
		r.st.Vars[k] = v
	}
	taken := out.Events
	if len(taken) == 0 && out.Event != nil {
		taken = []core.Event{*out.Event}
	}
	for _, ev := range taken {
		if ev.DedupeKey != "" {
			r.st.Consumed = append(r.st.Consumed, ev.DedupeKey)
		}
	}
	r.st.Pending = pending(r.st.Pending, out.Leftover, r.st.Consumed)
	if out.Waited {
		r.waited = spec.ID
	}
	r.recordFailure(spec.ID, number, out, exhausted)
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
			if cut {
				out.Port = core.PortInterrupted
			}
			r.st.Outputs[spec.ID] = out.Output
			r.st.Ports[spec.ID] = out.Port
			r.recordFailure(spec.ID, number, out, nil)
		}
		for k, v := range set {
			r.st.Vars[k] = v
		}
	}

	nr.Port, nr.Output = out.Port, out.Output
	nr.Status = core.NodeRunDone
	if isFailure(out) || (out.Final != nil && out.Final.Status == core.WorkflowRunFailed) {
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
		if err := r.e.d.WorkflowRuns.SaveState(ctx, r.st); err != nil {
			return nil, fmt.Errorf("save state: %w", err)
		}
		return nil, nil
	}, nil); err != nil {
		return core.Outcome{}, err
	}
	return out, nil
}

// execute runs the node type; the budget is returned when it ran out.
func (r *run) execute(ctx context.Context, spec core.NodeSpec, number int, prefix string, started, since time.Time) (core.Outcome, *core.FailureBudget, error) {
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
		msg := fmt.Sprintf("unknown node type %q", spec.Type)
		if h := r.e.d.UnknownTypeHint; h != nil {
			if hint := h(spec.Type); hint != "" {
				msg += ": " + hint
			}
		}
		return failed(errors.New(msg)), nil, nil
	}
	x := core.ExecContext{
		WorkflowRun: r.in, Workflow: r.def, Node: spec.ID, Number: number, Prefix: prefix,
		StartedAt: started, EventsSince: since, RunStartedAt: r.createdAt, Consumed: slices.Clone(r.st.Consumed), Pending: slices.Clone(r.st.Pending), Env: r.env(),
		Durable: interruptible{Durable: r.d, r: r}, Jobs: r.e.d.Jobs, Events: r.e.d.Events, Eval: r.e.d.Eval,
		Interrupted: r.interrupted,
		Displace: func(ctx context.Context, nodeID string, number int, byChildID string) error {
			return r.e.Displace(ctx, r.in, nodeID, number, byChildID)
		},
	}
	out, err := typ.Execute(ctx, x, spec)
	if err := r.check(ctx, err); err != nil {
		return core.Outcome{}, nil, err
	}
	if err != nil {
		return failed(err), nil, nil
	}
	if out.Final == nil && out.Port != "" && out.Port != core.PortInterrupted && !slices.Contains(typ.Ports(spec), out.Port) {
		// e.g. a worker reporting a verdict the node does not declare: a
		// node failure (on failed), not a dead workflow run
		return failed(fmt.Errorf("node %q: %w %q (declared: %s)", spec.ID, core.ErrUndeclaredPort, out.Port, strings.Join(typ.Ports(spec), ", "))), nil, nil
	}
	return out, nil, nil
}

// interrupted reports whether the workflow run took an interrupt; until it
// did, it takes a pending one (a Recv that does not wait, journaled like
// any Recv). Once taken, later interrupts stay on the topic, unread: the
// interrupted route runs to its end.
func (r *run) interrupted(ctx context.Context) (bool, error) {
	if r.st.Interrupted {
		return true, nil
	}
	var msg core.Interrupt
	ok, err := r.d.Recv(ctx, core.TopicInterrupt, -1, &msg)
	if err != nil {
		return false, fmt.Errorf("take interrupt: %w", err)
	}
	if ok {
		r.e.d.Logger.Info("workflow run interrupted", "workflow_run", r.in.WorkflowRunID, "node", r.st.Node)
		r.st.Interrupted = true
		r.st.InterruptedBy = msg.Cause
	}
	return ok, nil
}

// interruptible is the Durable of node types: a Recv takes a pending
// interrupt first and then does not wait (core.ErrInterrupted). An
// interrupt that comes while it waits reaches it through Engine.Interrupt,
// which cuts the wait short (the node run's job or subscription is
// cancelled, the workflow run's children are interrupted).
type interruptible struct {
	core.Durable
	r *run
}

func (d interruptible) Recv(ctx context.Context, topic string, timeout time.Duration, out any) (bool, error) {
	if !d.r.st.Interrupted {
		taken, err := d.r.interrupted(ctx)
		if err != nil {
			return false, err
		}
		if taken {
			return false, fmt.Errorf("recv %s: %w", topic, core.ErrInterrupted)
		}
	}
	return d.Durable.Recv(ctx, topic, timeout, out)
}

// isFailure reports whether an outcome leaves through a failure port.
func isFailure(out core.Outcome) bool {
	return out.Final == nil && (out.Port == PortFailed || out.Port == PortExhausted || out.Failed)
}

// recordFailure keeps the last failed node run in the state (failure in the
// scope) and clears it when the node it names leaves through another
// port. An end node neither records nor clears.
func (r *run) recordFailure(node string, number int, out core.Outcome, exhausted *core.FailureBudget) {
	switch {
	case isFailure(out):
		f := &core.Failure{Node: node, Number: number, Port: out.Port}
		if out.Port == PortExhausted {
			f.Budget = exhausted
		}
		f.Error, _ = out.Output["error"].(string)
		r.st.Failure = f
	case out.Final == nil && r.st.Failure != nil && r.st.Failure.Node == node:
		r.st.Failure = nil
	}
}

// check returns err when it must abort the workflow run: interruption or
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

// abort ends a workflow run after an error from a durable operation of the
// engine itself. Interruption is returned as is.
func (r *run) abort(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted: %w", ctx.Err())
	}
	r.e.d.Logger.Error("workflow run aborted", "workflow_run", r.in.WorkflowRunID, "error", err)
	return r.finish(ctx, core.WorkflowRunFailed, err.Error())
}

type finishResult struct {
	Status core.WorkflowRunStatus
	Output map[string]any
	Error  string
}

// finish renders the output, records the end of the workflow run and notifies
// the parent. It runs on every exit path.
func (r *run) finish(ctx context.Context, status core.WorkflowRunStatus, errMsg string) error {
	res := finishResult{Status: status, Error: errMsg}
	if msg, err := r.terminateAsync(ctx); err != nil {
		return err
	} else if msg != "" {
		res = finishResult{Status: core.WorkflowRunFailed, Error: joinErr(errMsg, msg)}
	}
	err := r.d.Step(ctx, "finish", func(ctx context.Context) (any, error) {
		out := res
		if out.Status == core.WorkflowRunSuccess && len(r.def.Output) > 0 {
			v, err := r.e.d.Eval.Render(ctx, r.env(), r.def.Output)
			if err != nil {
				out.Status, out.Error = core.WorkflowRunFailed, fmt.Sprintf("render output: %v", err)
			} else if m, ok := v.(map[string]any); ok {
				out.Output = m
			}
		}
		if rn := r.in.ResultNode; rn != "" {
			out.Output = copyMap(r.st.Outputs[rn])
			if msg, ok := out.Output["error"].(string); ok && out.Error == "" && out.Status != core.WorkflowRunSuccess {
				out.Error = msg
			}
		}
		// the workflow run may end before init (workflow not loadable)
		if err := r.e.d.WorkflowRuns.Create(ctx, r.workflowRun(r.e.d.Clock.Now())); err != nil {
			return nil, fmt.Errorf("create workflow run: %w", err)
		}
		end := core.WorkflowRunEnd{Status: out.Status, Output: out.Output, Error: out.Error, At: r.e.d.Clock.Now()}
		var st *core.WorkflowRunState
		if r.st.WorkflowRunID != "" {
			st = &r.st
		}
		if err := r.e.end(ctx, r.in.WorkflowRunID, end, st); err != nil {
			return nil, err
		}
		return out, nil
	}, &res)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted: %w", ctx.Err())
		}
		r.e.d.Logger.Error("finish failed", "workflow_run", r.in.WorkflowRunID, "error", err)
		res = finishResult{Status: core.WorkflowRunFailed, Error: fmt.Sprintf("%s; finish: %v", errMsg, err)}
	}
	if r.in.ParentID == "" {
		return nil
	}
	if r.in.Async {
		created := r.createdAt
		if created.IsZero() {
			created = r.e.d.Clock.Now()
		}
		child := r.workflowRun(created)
		child.Status, child.Output, child.Error = res.Status, res.Output, res.Error
		return r.e.publishAsyncFinished(ctx, child)
	}
	msg := core.ChildResult{WorkflowRunID: r.in.WorkflowRunID, Key: r.in.Key, Status: res.Status, Output: res.Output, Error: res.Error}
	if err := r.d.Send(ctx, r.in.ParentID, core.TopicChild, msg); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted: %w", ctx.Err())
		}
		r.e.d.Logger.Error("notify parent failed", "workflow_run", r.in.WorkflowRunID, "error", err)
	}
	return nil
}

func joinErr(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// cancelUnstartedAsync cancels the async children that were started but have
// not recorded their workflow run yet (the record is created by the child's
// own first step), so a parent that ends at once leaves none behind. It
// returns a message when that failed.
func (r *run) cancelUnstartedAsync(ctx context.Context) string {
	asyncNodes := map[string]bool{}
	for _, n := range r.def.Nodes {
		if n.Type == "async" {
			asyncNodes[n.ID] = true
		}
	}
	if len(asyncNodes) == 0 || r.e.d.NodeRuns == nil {
		return ""
	}
	runs, err := r.e.d.NodeRuns.List(ctx, r.in.WorkflowRunID)
	if err != nil {
		return fmt.Sprintf("list node runs: %v", err)
	}
	for _, nr := range runs {
		id, _ := nr.Output["workflow_run_id"].(string)
		if !asyncNodes[nr.NodeID] || id == "" {
			continue
		}
		if r.e.host == nil {
			return fmt.Sprintf("terminate async child %s: no workflow host bound to the engine", id)
		}
		// cancel first: the child may record itself at any moment; whatever
		// it recorded by now is terminated
		if err := r.e.host.Cancel(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return fmt.Sprintf("terminate async child %s: %v", id, err)
		}
		if err := r.e.Terminate(ctx, r.e.host, id); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return fmt.Sprintf("terminate async child %s: %v", id, err)
		}
	}
	return ""
}

// terminateAsync terminates the running async children of the workflow run
// before its end is recorded (a step, replay-safe: a child that already
// ended is skipped). It returns a message when that failed, which fails the
// workflow run; the error is only an interruption of the execution.
func (r *run) terminateAsync(ctx context.Context) (string, error) {
	var msg string
	err := r.d.Step(ctx, "finish/async", func(ctx context.Context) (any, error) {
		if r.e.d.Reader == nil {
			return "", nil
		}
		children, err := r.e.d.Reader.List(ctx, core.WorkflowRunFilter{ParentID: r.in.WorkflowRunID, Status: core.WorkflowRunRunning})
		if err != nil {
			return fmt.Sprintf("list async children: %v", err), nil
		}
		for _, c := range children {
			if !c.Async {
				continue
			}
			if r.e.host == nil {
				return fmt.Sprintf("terminate async child %s: no workflow host bound to the engine", c.ID), nil
			}
			if err := r.e.Terminate(ctx, r.e.host, c.ID); err != nil && !errors.Is(err, core.ErrWorkflowRunEnded) {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("terminate async child: %w", ctx.Err())
				}
				return fmt.Sprintf("terminate async child %s: %v", c.ID, err), nil
			}
		}
		return r.cancelUnstartedAsync(ctx), nil
	}, &msg)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("interrupted: %w", ctx.Err())
		}
		return fmt.Sprintf("terminate async children: %v", err), nil
	}
	return msg, nil
}

// publishAsyncFinished publishes async.finished for an ended async child; a
// failure is logged, as the end of the child is recorded already, except an
// interruption of the execution, which is returned so that a replay publishes
// again. A replay publishes nothing twice: the dedupe key is the child's id.
func (e *Engine) publishAsyncFinished(ctx context.Context, child core.WorkflowRun) error {
	if e.d.Publisher == nil {
		e.d.Logger.Warn("async child ended: no event publisher", "workflow_run", child.ID)
		return nil
	}
	if err := e.d.Publisher.Publish(ctx, core.AsyncFinishedEvent(child, e.d.Clock.Now())); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted: %w", ctx.Err())
		}
		e.d.Logger.Error("publish async.finished failed", "workflow_run", child.ID, "error", err)
	}
	return nil
}

// end records the end of a workflow run (the workflow run writer releases what
// it held on workers) and its last state, if any, without pending events:
// nothing waits for them any more. Every workflow run ends through it, in the
// workflow (finish) or from the outside (Terminate).
func (e *Engine) end(ctx context.Context, id string, end core.WorkflowRunEnd, st *core.WorkflowRunState) error {
	if err := e.d.WorkflowRuns.Finish(ctx, id, end); err != nil {
		return fmt.Errorf("finish workflow run: %w", err)
	}
	if st == nil {
		return nil
	}
	st.Pending = nil
	if err := e.d.WorkflowRuns.SaveState(ctx, *st); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	return nil
}

// Terminate stops a running workflow run from the outside, for good: its
// workflow is cancelled (w), so it neither continues nor resumes after a
// restart. Then the running children of its map nodes are terminated,
// their items settled (settleMaps), the node runs in progress are closed
// (closeNodeRuns), the workflow run ends with
// status terminated (end: its workspaces are released) and its parent, if
// any, is notified like at any end. A terminated child is a failed item
// for its parent's map. ErrWorkflowRunEnded when the workflow run already ended;
// calling it again while a termination is in progress completes it.
func (e *Engine) Terminate(ctx context.Context, w core.WorkflowControl, id string) error {
	return e.terminate(ctx, w, id, "")
}

// terminate is Terminate with a reason, which becomes the Error of the end
// (the children of the workflow run get none).
func (e *Engine) terminate(ctx context.Context, w core.WorkflowControl, id, reason string) error {
	inst, err := e.d.Reader.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("terminate %s: %w", id, err)
	}
	if inst.Status != core.WorkflowRunRunning {
		return fmt.Errorf("terminate %s: %w (%s)", id, core.ErrWorkflowRunEnded, inst.Status)
	}
	// first, so that a parent never reacts to the end of its children
	if err := w.Cancel(ctx, id); err != nil {
		return fmt.Errorf("terminate %s: %w", id, err)
	}
	e.d.Logger.Info("workflow run terminated", "workflow_run", id)
	children, err := e.d.Reader.List(ctx, core.WorkflowRunFilter{ParentID: id, Status: core.WorkflowRunRunning})
	if err != nil {
		return fmt.Errorf("terminate %s: children: %w", id, err)
	}
	for _, c := range children {
		if err := e.terminate(ctx, w, c.ID, ""); err != nil && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return err
		}
	}
	if err := e.settleMaps(ctx, w, id); err != nil {
		return fmt.Errorf("terminate %s: %w", id, err)
	}
	if err := e.closeNodeRuns(ctx, id); err != nil {
		return fmt.Errorf("terminate %s: %w", id, err)
	}
	// the workflow may have recorded its own end right before it was
	// cancelled: that end stays, the parent is notified of it (again)
	if inst, err = e.d.Reader.Get(ctx, id); err != nil {
		return fmt.Errorf("terminate %s: %w", id, err)
	}
	if inst.Status == core.WorkflowRunRunning {
		var st *core.WorkflowRunState
		switch s, err := e.d.Reader.State(ctx, id); {
		case err == nil:
			st = &s
		case !errors.Is(err, core.ErrNotFound):
			return fmt.Errorf("terminate %s: %w", id, err)
		}
		end := core.WorkflowRunEnd{Status: core.WorkflowRunTerminated, Error: reason, At: e.d.Clock.Now()}
		if err := e.end(ctx, id, end, st); err != nil {
			return fmt.Errorf("terminate %s: %w", id, err)
		}
		inst.Status, inst.Output, inst.Error = end.Status, end.Output, end.Error
	}
	if inst.ParentID == "" {
		return nil
	}
	if inst.Async {
		if err := e.publishAsyncFinished(ctx, inst); err != nil {
			return fmt.Errorf("terminate %s: %w", id, err)
		}
		return nil
	}
	msg := core.ChildResult{WorkflowRunID: id, Key: inst.Key, Status: inst.Status, Output: inst.Output, Error: inst.Error}
	if err := w.Send(ctx, inst.ParentID, core.TopicChild, msg); err != nil && !errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("terminate %s: notify parent: %w", id, err)
	}
	return nil
}

// Displace ends the unfinished async child of node nodeID in the workflow
// run parent, before the child byChildID of node run number starts: the
// running recorded children of the node, and the child of the latest earlier
// node run that has a workflow_run_id (it may not have recorded itself yet).
// Each is cancelled and ends terminated with the error "displaced by
// <byChildID>", publishing async.finished; one that ended already is
// skipped, so a replay displaces nothing twice.
func (e *Engine) Displace(ctx context.Context, parent core.RunInput, nodeID string, number int, byChildID string) error {
	if e.host == nil {
		return errors.New("displace: no workflow host bound to the engine")
	}
	var ids []string
	children, err := e.d.Reader.List(ctx, core.WorkflowRunFilter{ParentID: parent.WorkflowRunID, Status: core.WorkflowRunRunning})
	if err != nil {
		return fmt.Errorf("displace: list children: %w", err)
	}
	for _, c := range children {
		if c.Async && c.ParentNode == nodeID && c.ID != byChildID {
			ids = append(ids, c.ID)
		}
	}
	runs, err := e.d.NodeRuns.List(ctx, parent.WorkflowRunID)
	if err != nil {
		return fmt.Errorf("displace: list node runs: %w", err)
	}
	prev, prevID := 0, ""
	for _, nr := range runs {
		id, _ := nr.Output["workflow_run_id"].(string)
		if nr.NodeID == nodeID && nr.Number < number && nr.Number > prev && id != "" {
			prev, prevID = nr.Number, id
		}
	}
	if prevID != "" && !slices.Contains(ids, prevID) {
		ids = append(ids, prevID)
	}
	reason := "displaced by " + byChildID
	for _, id := range ids {
		// cancel first: the child may record itself at any moment
		if err := e.host.Cancel(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return fmt.Errorf("displace %s: %w", id, err)
		}
		inst, err := e.d.Reader.Get(ctx, id)
		switch {
		case errors.Is(err, core.ErrNotFound):
			now := e.d.Clock.Now()
			inst = core.WorkflowRun{
				ID: id, ParentID: parent.WorkflowRunID, ParentNode: nodeID, SandboxRunID: parent.SandboxRunID,
				Async: true, ParentNodeRun: prev, Subject: parent.Subject, Status: core.WorkflowRunRunning,
				CreatedAt: now, UpdatedAt: now,
			}
			if err := e.d.WorkflowRuns.Create(ctx, inst); err != nil {
				return fmt.Errorf("displace %s: %w", id, err)
			}
		case err != nil:
			return fmt.Errorf("displace %s: %w", id, err)
		case inst.Status != core.WorkflowRunRunning:
			continue
		}
		if err := e.terminate(ctx, lenientCancel{e.host}, id, reason); err != nil && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return fmt.Errorf("displace %s: %w", id, err)
		}
	}
	return nil
}

// lenientCancel is a host whose Cancel accepts a workflow that is not there
// (a child that was started but is not known to the host yet).
type lenientCancel struct{ core.WorkflowControl }

func (l lenientCancel) Cancel(ctx context.Context, id string) error {
	if err := l.WorkflowControl.Cancel(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	return nil
}

// settleMaps records, in the map expansions of a terminated workflow run,
// the end of the children its cancelled workflow no longer receives: a
// running item whose child ended takes the child's output and the item
// status of its end (core.MapItemStatusOf), as if the map had received it.
func (e *Engine) settleMaps(ctx context.Context, w core.WorkflowControl, id string) error {
	exps, err := e.d.Maps.List(ctx, id)
	if err != nil {
		return fmt.Errorf("maps: %w", err)
	}
	for _, exp := range exps {
		changed := false
		for i := range exp.Items {
			it := &exp.Items[i]
			if it.Status != core.MapItemRunning || it.ChildID == "" {
				continue
			}
			child, err := e.d.Reader.Get(ctx, it.ChildID)
			if errors.Is(err, core.ErrNotFound) {
				if err := e.settleUnrecorded(ctx, w, exp, it); err != nil {
					return err
				}
				changed = true
				continue
			}
			if err != nil {
				return fmt.Errorf("map %s item %s: %w", exp.NodeID, it.Key, err)
			}
			if child.Status == core.WorkflowRunRunning {
				continue
			}
			it.Status, it.Output = core.MapItemStatusOf(child.Status), child.Output
			changed = true
		}
		if !changed {
			continue
		}
		if err := e.d.Maps.Upsert(ctx, exp); err != nil {
			return fmt.Errorf("map %s: %w", exp.NodeID, err)
		}
	}
	return nil
}

// settleUnrecorded settles a running item whose child has no workflow run
// record: the scheduler stored the item before it started the child, so the
// child may be starting. It is cancelled first (it may record itself at any
// moment), a record that appeared is terminated, and the item is failed. When
// the workflow host does not know the child it never started: the item is
// pending again, as before the start.
func (e *Engine) settleUnrecorded(ctx context.Context, w core.WorkflowControl, exp core.MapExpansion, it *core.MapItem) error {
	switch err := w.Cancel(ctx, it.ChildID); {
	case errors.Is(err, core.ErrNotFound):
		it.Attempt--
		it.ChildID = ""
		if it.Attempt >= 1 {
			it.ChildID = core.MapChildID(exp.WorkflowRunID, exp.NodeID, it.Key, it.Attempt)
		}
		it.Status = core.MapItemPending
		return nil
	case err != nil && !errors.Is(err, core.ErrWorkflowRunEnded):
		return fmt.Errorf("map %s item %s: cancel child %s: %w", exp.NodeID, it.Key, it.ChildID, err)
	}
	if err := e.Terminate(ctx, w, it.ChildID); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrWorkflowRunEnded) {
		return fmt.Errorf("map %s item %s: %w", exp.NodeID, it.Key, err)
	}
	it.Status = core.MapItemFailed
	return nil
}

// closeNodeRuns ends the node runs a terminated workflow run had in progress:
// each is cut short (cutNodeRun) and its run is marked terminated.
func (e *Engine) closeNodeRuns(ctx context.Context, id string) error {
	runs, err := e.runningNodeRuns(ctx, id)
	if err != nil {
		return err
	}
	for _, nr := range runs {
		if err := e.cutNodeRun(ctx, nr); err != nil {
			return err
		}
		nr.Status, nr.FinishedAt = core.NodeRunTerminated, e.d.Clock.Now()
		if err := e.d.NodeRuns.Upsert(ctx, nr); err != nil {
			return fmt.Errorf("node %s: %w", core.NodeRunID(id, nr.NodeID, nr.Number), err)
		}
	}
	return nil
}

// runningNodeRuns returns the node runs of a workflow run in progress.
func (e *Engine) runningNodeRuns(ctx context.Context, id string) ([]core.NodeRun, error) {
	runs, err := e.d.NodeRuns.List(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("node runs: %w", err)
	}
	var out []core.NodeRun
	for _, nr := range runs {
		if nr.Status == core.NodeRunRunning {
			out = append(out, nr)
		}
	}
	return out, nil
}

// cutNodeRun cuts a node run short: its job and its subscription (both
// identified by core.NodeRunID) are cancelled, so no worker runs the job any
// more and no event is delivered to the wait; a workflow waiting for
// either gets the cancellation.
func (e *Engine) cutNodeRun(ctx context.Context, nr core.NodeRun) error {
	jobID := core.NodeRunID(nr.WorkflowRunID, nr.NodeID, nr.Number)
	if err := e.d.Jobs.Cancel(ctx, jobID); err != nil {
		return fmt.Errorf("node %s: %w", jobID, err)
	}
	if err := e.d.Events.Cancel(ctx, nr.WorkflowRunID, jobID); err != nil {
		return fmt.Errorf("node %s: %w", jobID, err)
	}
	return nil
}

// Interrupt asks a running workflow run to stop gracefully: an interrupt is
// sent to its workflow (core.TopicInterrupt, durable), which takes it
// when the node in progress finishes or waits; that node leaves through
// the port interrupted, routed like any port (on, then defaults.on), and
// the workflow run ends with status interrupted wherever that route ends
// (at once without one). A node waiting is cut short: its job or
// subscription is cancelled (cutNodeRun) and the running children of the
// workflow run are interrupted, each ending through its own route, so a map
// waits for them. ErrWorkflowRunEnded when the workflow run already ended. Once
// the workflow run took an interrupt, another does nothing; until then it
// is delivered and cut short again (harmless: one is taken), which
// completes an interrupt that was cut short itself. cause is the event that
// caused the interrupt (nil for a manual one); it is stored in the state
// (InterruptedBy) and passed on to the children.
func (e *Engine) Interrupt(ctx context.Context, w core.WorkflowControl, id string, cause *core.InterruptCause) error {
	inst, err := e.d.Reader.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("interrupt %s: %w", id, err)
	}
	if inst.Status != core.WorkflowRunRunning {
		return fmt.Errorf("interrupt %s: %w (%s)", id, core.ErrWorkflowRunEnded, inst.Status)
	}
	if taken, err := e.taken(ctx, id); err != nil || taken {
		return err
	}
	if err := w.Send(ctx, id, core.TopicInterrupt, core.Interrupt{At: e.d.Clock.Now(), Cause: cause}); err != nil {
		return fmt.Errorf("interrupt %s: %w", id, err)
	}
	e.d.Logger.Info("workflow run interrupt sent", "workflow_run", id)
	// what is in progress now started before the send: either it waits
	// and is cut short below, or it takes the interrupt itself
	runs, err := e.runningNodeRuns(ctx, id)
	if err != nil {
		return fmt.Errorf("interrupt %s: %w", id, err)
	}
	children, err := e.d.Reader.List(ctx, core.WorkflowRunFilter{ParentID: id, Status: core.WorkflowRunRunning})
	if err != nil {
		return fmt.Errorf("interrupt %s: children: %w", id, err)
	}
	// taken meanwhile: what runs now is the interrupted route, not to be cut
	if taken, err := e.taken(ctx, id); err != nil || taken {
		return err
	}
	for _, nr := range runs {
		if err := e.cutNodeRun(ctx, nr); err != nil {
			return fmt.Errorf("interrupt %s: %w", id, err)
		}
	}
	for _, c := range children {
		if err := e.Interrupt(ctx, w, c.ID, cause); err != nil && !errors.Is(err, core.ErrWorkflowRunEnded) {
			return err
		}
	}
	return nil
}

// taken reports whether a workflow run took an interrupt (its state).
func (e *Engine) taken(ctx context.Context, id string) (bool, error) {
	st, err := e.d.Reader.State(ctx, id)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("interrupt %s: %w", id, err)
	}
	return st.Interrupted, nil
}

// env returns the evaluation environment of the current state.
func (r *run) env() core.EvalEnv {
	nodes := make(map[string]any, len(r.st.Outputs))
	for k, v := range r.st.Outputs {
		nodes[k] = v
	}
	scope := map[string]any{"input": r.in.Input, "vars": r.st.Vars, "nodes": nodes, "failure": nil, "now": r.st.LastStartedAt.UTC().Format(time.RFC3339)}
	if r.st.Failure != nil {
		scope["failure"] = r.st.Failure
	}
	return core.EvalEnv{Lib: r.lib, Scope: scope}
}

func failed(err error) core.Outcome {
	return core.Outcome{Port: PortFailed, Output: map[string]any{"error": err.Error()}}
}

func libSources(def core.Workflow) []string {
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

// pending merges the leftovers of a wait into the workflow run's pending
// events: one per dedupe key, none already consumed, ordered by At (then
// arrival).
func pending(cur, leftover []core.Event, consumed []string) []core.Event {
	var out []core.Event
	seen := map[string]bool{}
	for _, ev := range append(slices.Clone(cur), leftover...) {
		if seen[ev.DedupeKey] || slices.Contains(consumed, ev.DedupeKey) {
			continue
		}
		seen[ev.DedupeKey] = true
		out = append(out, ev)
	}
	slices.SortStableFunc(out, func(a, b core.Event) int { return a.At.Compare(b.At) })
	return out
}
