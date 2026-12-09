package nodes

import (
	"context"
	"encoding/json"
	"fmt"

	"orc/internal/core"
)

// Wait waits for a domain event through core.EventWaiter.
type Wait struct{}

// NewWait returns the wait node type.
func NewWait() Wait { return Wait{} }

// Ports: one per event type of event, plus timeout when set.
func (Wait) Ports(spec core.NodeSpec) []string {
	var ports []string
	for _, e := range eventEntries(spec.Attrs["event"]) {
		if t, ok := e["type"].(string); ok {
			ports = append(ports, t)
		}
	}
	if _, ok := spec.Attrs["timeout"]; ok {
		ports = append(ports, PortTimeout)
	}
	return ports
}

// eventEntries returns the mapping entries of a wait's event list.
func eventEntries(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// waitForm is the only form of a wait's events, quoted in problems.
const waitForm = "event: [{type: <event type>, match: {...}}, ...]"

// Validate checks event (a non-empty list of {type, match} with unique
// types) and timeout.
func (Wait) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	if _, ok := spec.Attrs["match"]; ok {
		return []core.Problem{problem(spec, "match", "wait has no match: give each event its own, %s", waitForm)}
	}
	probs := checkAttrs(spec, []attr{
		{name: "event", kind: kindAny},
		{name: "timeout", kind: kindDuration},
	})
	list, ok := spec.Attrs["event"].([]any)
	_, hasEvent := spec.Attrs["event"]
	_, hasTimeout := spec.Attrs["timeout"]
	switch {
	case hasEvent && !ok && spec.Attrs["event"] != nil:
		return append(probs, problem(spec, "event", "event must be a list: %s", waitForm))
	case len(list) == 0 && !hasTimeout:
		return append(probs, problem(spec, "", "wait needs a non-empty event list or a timeout: %s", waitForm))
	}
	seen := map[string]bool{}
	for i, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			probs = append(probs, problem(spec, "event", "event[%d] must be a mapping {type, match}: %s", i, waitForm))
			continue
		}
		for k := range m {
			if k != "type" && k != "match" {
				probs = append(probs, problem(spec, "event", "event[%d]: unknown key %q (type, match)", i, k))
			}
		}
		t, _ := m["type"].(string)
		switch {
		case t == "":
			probs = append(probs, problem(spec, "event", "event[%d]: type is required", i))
		case t == PortTimeout:
			probs = append(probs, problem(spec, "event", "event[%d]: type must not be %q", i, PortTimeout))
		case seen[t]:
			probs = append(probs, problem(spec, "event", "event[%d]: type %s appears twice", i, t))
		}
		seen[t] = true
		if mt, has := m["match"]; has {
			if _, ok := mt.(map[string]any); !ok {
				probs = append(probs, problem(spec, "event", "event[%d]: match must be a mapping", i))
			}
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute renders the event filters and waits for an event; the port is
// its type (interrupted when the wait was cut short). Unless it took a
// pending event, the node run Waited: the node's next node run accepts events
// since its end.
func (Wait) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	req := core.WaitRequest{
		SubscriptionID: core.NodeRunID(x.WorkflowRun.WorkflowRunID, x.Node, x.Number),
		WorkflowRunID:  x.WorkflowRun.WorkflowRunID,
		Node:           x.Node,
		Number:         x.Number,
		Prefix:         x.Prefix,
		Since:          x.EventsSince,
		Exclude:        x.Consumed,
		Pending:        x.Pending,
	}
	if t, ok := spec.Attrs["timeout"].(string); ok {
		var rendered string
		if err := x.Durable.Step(ctx, x.Prefix+"/timeout", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, x.Env, t)
			if err != nil {
				return nil, fmt.Errorf("render timeout: %w", err)
			}
			s, _ := v.(string)
			return s, nil
		}, &rendered); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
		if rendered == "" {
			return core.Outcome{}, fmt.Errorf("node %s: timeout is empty", spec.ID)
		}
		d, err := parseRenderedDuration(rendered)
		if err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: timeout: %w", spec.ID, err)
		}
		if d <= 0 {
			return core.Outcome{Port: PortTimeout, Output: map[string]any{}, Waited: true}, nil
		}
		req.Timeout = d
	}
	var rendered []struct {
		Type  string         `json:"type"`
		Match map[string]any `json:"match"`
	}
	if len(eventEntries(spec.Attrs["event"])) > 0 {
		if err := x.Durable.Step(ctx, x.Prefix+"/match", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, x.Env, spec.Attrs["event"])
			if err != nil {
				return nil, fmt.Errorf("render event: %w", err)
			}
			return v, nil
		}, &rendered); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
		for _, e := range rendered {
			req.Events = append(req.Events, core.EventFilter{Type: e.Type, Match: e.Match})
		}
	}
	res, err := x.Events.Wait(ctx, x.Durable, req)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("wait: %w", err)
	}
	waited := !res.FromPending
	switch {
	case res.Interrupted:
		return core.Outcome{Port: core.PortInterrupted, Output: map[string]any{}, Leftover: res.Leftover, Waited: waited}, nil
	case res.TimedOut:
		return core.Outcome{Port: PortTimeout, Output: map[string]any{}, Leftover: res.Leftover, Waited: waited}, nil
	}
	port := res.Event.Type
	b, err := json.Marshal(res.Event)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("encode event: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return core.Outcome{}, fmt.Errorf("decode event: %w", err)
	}
	ev := res.Event
	return core.Outcome{Port: port, Output: out, Event: &ev, Leftover: res.Leftover, Waited: waited}, nil
}
