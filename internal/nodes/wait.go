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

// Ports: event for a single type, one port per type for a list, plus
// timeout when set.
func (Wait) Ports(spec core.NodeSpec) []string {
	var ports []string
	switch v := spec.Attrs["event"].(type) {
	case string:
		ports = append(ports, PortEvent)
	default:
		types, _ := stringList(v)
		ports = append(ports, types...)
	}
	if _, ok := spec.Attrs["timeout"]; ok {
		ports = append(ports, PortTimeout)
	}
	return ports
}

// Validate checks event, match and timeout.
func (Wait) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{
		{name: "event", kind: kindStringOrList, required: true},
		{name: "match", kind: kindMap},
		{name: "timeout", kind: kindDuration},
	})
	if types, ok := stringOrList(spec.Attrs["event"]); ok {
		seen := map[string]bool{}
		for _, t := range types {
			if t == "" || seen[t] || t == PortTimeout {
				probs = append(probs, problem(spec, "event", "event types must be unique, non-empty and not %q", PortTimeout))
				break
			}
			seen[t] = true
		}
		if len(types) == 0 {
			probs = append(probs, problem(spec, "event", "event list is empty"))
		}
	}
	return append(probs, noWorkspace(spec)...)
}

// Execute renders match and waits for the event.
func (Wait) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	types, _ := stringOrList(spec.Attrs["event"])
	_, single := spec.Attrs["event"].(string)
	req := core.WaitRequest{
		SubscriptionID: fmt.Sprintf("%s/%s/%d", x.Instance.InstanceID, x.Node, x.Visit),
		InstanceID:     x.Instance.InstanceID,
		Prefix:         x.Prefix,
		Types:          types,
		Since:          x.EventsSince,
		Exclude:        x.Consumed,
	}
	if t, ok := spec.Attrs["timeout"].(string); ok {
		d, err := parseDuration(t)
		if err != nil {
			return core.Outcome{}, err
		}
		req.Timeout = d
	}
	if m, ok := spec.Attrs["match"]; ok {
		if err := x.Durable.Step(ctx, x.Prefix+"/match", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, x.Env, m)
			if err != nil {
				return nil, fmt.Errorf("render match: %w", err)
			}
			return v, nil
		}, &req.Match); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
	}
	res, err := x.Events.Wait(ctx, x.Durable, req)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("wait: %w", err)
	}
	if res.TimedOut {
		return core.Outcome{Port: PortTimeout, Output: map[string]any{}}, nil
	}
	port := res.Event.Type
	if single {
		port = PortEvent
	}
	b, err := json.Marshal(res.Event)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("encode event: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return core.Outcome{}, fmt.Errorf("decode event: %w", err)
	}
	ev := res.Event
	return core.Outcome{Port: port, Output: out, Event: &ev}, nil
}
