package wftest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"orc/internal/core"
)

// wrapped is a registered node type with its Execute replaced by the
// session's: fakes, the guard for non-hermetic types and the emit rules.
// Ports and Validate are the real ones.
type wrapped struct {
	core.NodeType
	name string
	s    *Session
}

// typeLookup serves the real node types wrapped.
type typeLookup struct {
	inner core.Lookup[core.NodeType]
	s     *Session
}

func (l typeLookup) Get(name string) (core.NodeType, bool) {
	t, ok := l.inner.Get(name)
	if !ok {
		return nil, false
	}
	return wrapped{NodeType: t, name: name, s: l.s}, true
}

func (l typeLookup) Names() []string { return l.inner.Names() }

// Execute picks what runs for the node run: a fake of the node id, a fake of
// the node type, the real hermetic type, else nothing.
func (w wrapped) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	out, emit, err := w.execute(ctx, x, spec)
	if err == nil || !errors.Is(err, errGuard) {
		emit = append(emit, w.s.after[nodeRef{spec.ID, x.Number}]...)
		for _, ev := range emit {
			if perr := w.s.publish(ctx, ev); perr != nil {
				return core.Outcome{}, perr
			}
		}
	}
	return out, err
}

// errGuard marks an error that is a failed test, not a failed node run of the
// workflow under test.
var errGuard = errors.New("workflow test")

func (w wrapped) execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, []core.Event, error) {
	s := w.s
	call := Call{Node: spec.ID, Number: x.Number, Type: w.name, Params: renderParams(ctx, x, spec), Input: x.WorkflowRun.Input}
	call.Vars, _ = x.Env.Scope["vars"].(map[string]any)
	if nodes, ok := x.Env.Scope["nodes"].(map[string]any); ok {
		call.Outputs = map[string]map[string]any{}
		for k, v := range nodes {
			call.Outputs[k], _ = v.(map[string]any)
		}
	}
	s.trace.nodeParams(core.NodeRunID(x.WorkflowRun.WorkflowRunID, spec.ID, x.Number), call.Params)
	nf, jf := s.pick(spec.ID, w.name)
	switch {
	case nf != nil:
		s.trace.call(call)
		r := nf.Behavior(call)
		if r.Fail != "" {
			return core.Outcome{}, r.Emit, errors.New(r.Fail)
		}
		if ports := w.Ports(spec); r.Port != "" && !slices.Contains(ports, r.Port) {
			msg := fmt.Sprintf("fake of node %s (%s) took port %q, which the node does not have (ports: %s)", spec.ID, w.name, r.Port, strings.Join(ports, ", "))
			s.trace.problem(msg)
			return core.Outcome{}, nil, fmt.Errorf("%w: %s", errGuard, msg)
		}
		return core.Outcome{Port: r.Port, Output: r.Output, Vars: r.Vars}, r.Emit, nil
	case jf != nil:
		x.Jobs = fakeJobs{typ: w.name, behavior: jf.Behavior, trace: s.trace}
		out, err := w.NodeType.Execute(ctx, x, spec)
		return out, nil, err
	}
	if h, ok := w.NodeType.(core.Hermetic); ok && h.Hermetic() {
		out, err := w.NodeType.Execute(ctx, x, spec)
		return out, nil, err
	}
	msg := fmt.Sprintf("no fake for node %s (%s)", spec.ID, w.name)
	s.trace.problem(msg)
	return core.Outcome{}, nil, fmt.Errorf("%w: %s", errGuard, msg)
}

// renderParams returns the attributes of the node with templates evaluated;
// the raw attributes when that fails.
func renderParams(ctx context.Context, x core.ExecContext, spec core.NodeSpec) map[string]any {
	if x.Eval != nil {
		if v, err := x.Eval.Render(ctx, x.Env, spec.Attrs); err == nil {
			if m, ok := v.(map[string]any); ok {
				return m
			}
		}
	}
	return spec.Attrs
}

// pick finds the fake of a node run: the node id before the node type, and at
// each level a node fake before a job fake.
func (s *Session) pick(id, typ string) (*NodeFake, *JobFake) {
	for i := range s.nodeFakes {
		if f := &s.nodeFakes[i]; f.Node == id {
			return f, nil
		}
	}
	for i := range s.jobFakes {
		if f := &s.jobFakes[i]; f.Node == id {
			return nil, f
		}
	}
	for i := range s.nodeFakes {
		if f := &s.nodeFakes[i]; f.Node == "" && f.Type == typ {
			return f, nil
		}
	}
	for i := range s.jobFakes {
		if f := &s.jobFakes[i]; f.Node == "" && f.Type == typ {
			return nil, f
		}
	}
	return nil, nil
}
