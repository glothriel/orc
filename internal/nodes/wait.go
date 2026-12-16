package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// Wait waits for a domain event through core.EventWaiter.
type Wait struct{}

// NewWait returns the wait node type.
func NewWait() Wait { return Wait{} }

func waitDef() core.NodeDef {
	return core.NodeDef{
		Type:    "wait",
		Summary: "Waits for an event delivered by a webhook or a poller and leaves through the port named after the event type. With only a `timeout` it is a durable timer. The wait survives control plane restarts.",
		Where:   whereControlPlane,
		Keys: []core.Key{
			{Name: "event", Kind: core.KindAny, Templated: true, Meaning: "list of `{type, match, priority, set}`: the events that end the wait; `type` is required and unique, `match` (a mapping) filters, `priority` ranks the entry, `set` (a mapping of templates, not with `batch`) is merged into `vars` when the entry's event is taken; required when `timeout` is absent"},
			{Name: "timeout", Kind: core.KindDuration, Templated: true, Meaning: "adds the port `timeout`; a static value is checked at load, a template is rendered when the node run starts; 0 or less leaves through `timeout` at once; without it the wait lasts for ever"},
			{Name: "batch", Kind: core.KindAny, Meaning: "`{max, quiet, max_delay}`, static values: one wake-up takes several events of the same type"},
		},
		Ports: []core.Port{
			{Name: "<event type>", When: "one port per `type` in `event`, named like the type"},
			{Name: PortTimeout, When: "the `timeout` passed; present when `timeout` is set"},
		},
		Outputs: []core.Field{
			{Name: "type", Type: "string", Meaning: "the event type"},
			{Name: "subject", Type: "string", Meaning: "the subject of the event"},
			{Name: "actor", Type: "mapping", Meaning: "who caused the event"},
			{Name: "data", Type: "mapping", Meaning: "the payload of the event"},
			{Name: "dedupe_key", Type: "string", Meaning: "the key that deduplicates the event"},
			{Name: "at", Type: "string", Meaning: "when the event happened"},
			{Name: "events", Type: "list", Meaning: "with `batch`: the whole batch, oldest first, each with the fields above"},
		},
		Prose: func() string { return waitProse },
	}
}

// Definition returns the definition of the wait node type.
func (Wait) Definition() core.NodeDef { return waitDef() }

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
	probs := checkAttrs(spec, waitDef().Keys)
	list, ok := spec.Attrs["event"].([]any)
	_, hasEvent := spec.Attrs["event"]
	_, hasTimeout := spec.Attrs["timeout"]
	switch {
	case hasEvent && !ok && spec.Attrs["event"] != nil:
		return append(probs, problem(spec, "event", "event must be a list: %s", waitForm))
	case len(list) == 0 && !hasTimeout:
		return append(probs, problem(spec, "", "wait needs a non-empty event list or a timeout: %s", waitForm))
	}
	if _, has := spec.Attrs["batch"]; has {
		probs = append(probs, validateBatch(spec, len(list) > 0)...)
	}
	seen := map[string]bool{}
	for i, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			probs = append(probs, problem(spec, "event", "event[%d] must be a mapping {type, match}: %s", i, waitForm))
			continue
		}
		for k := range m {
			if k != "type" && k != "match" && k != "priority" && k != "set" {
				probs = append(probs, problem(spec, "event", "event[%d]: unknown key %q (type, match, priority, set)", i, k))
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
		if p, has := m["priority"]; has && !validPriority(p) {
			probs = append(probs, problem(spec, "event", "event[%d]: priority must be an integer or a template (a string with {{)", i))
		}
		if st, has := m["set"]; has {
			if _, ok := st.(map[string]any); !ok {
				probs = append(probs, problem(spec, "event", "event[%d]: set must be a mapping", i))
			} else if _, batch := spec.Attrs["batch"]; batch {
				probs = append(probs, problem(spec, "event", "event[%d]: set is not allowed with batch", i))
			}
		}
		if mt, has := m["match"]; has {
			if _, ok := mt.(map[string]any); !ok {
				probs = append(probs, problem(spec, "event", "event[%d]: match must be a mapping", i))
			}
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// validPriority: a whole number, or a string with a template.
func validPriority(v any) bool {
	switch p := v.(type) {
	case float64:
		return p == math.Trunc(p) && !math.IsInf(p, 0)
	case int, int64:
		return true
	case string:
		return strings.Contains(p, "{{")
	}
	return false
}

// priorityValue converts a static or rendered priority to an integer.
func priorityValue(v any) (int, error) {
	switch p := v.(type) {
	case float64:
		if p == math.Trunc(p) && math.Abs(p) < 1<<53 {
			return int(p), nil
		}
	case int:
		return p, nil
	case int64:
		return int(p), nil
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
			return n, nil
		}
	}
	return 0, fmt.Errorf("%v is not an integer", v)
}

// priorityFunc returns the priority function of the entries, nil when none
// has a priority.
func priorityFunc(ctx context.Context, x core.ExecContext, entries []map[string]any) func(core.Event) (int, error) {
	byType := map[string]any{}
	for _, e := range entries {
		if p, has := e["priority"]; has {
			t, _ := e["type"].(string)
			byType[t] = p
		}
	}
	if len(byType) == 0 {
		return nil
	}
	index := map[string]int{}
	for i, e := range entries {
		t, _ := e["type"].(string)
		index[t] = i
	}
	return func(ev core.Event) (int, error) {
		p, has := byType[ev.Type]
		if !has {
			return 0, nil
		}
		if s, ok := p.(string); ok {
			m, err := eventMap(ev)
			if err != nil {
				return 0, err
			}
			v, err := x.Eval.Render(ctx, withScope(x.Env, map[string]any{"event": m}), s)
			if err != nil {
				return 0, fmt.Errorf("wait event[%d] %s: render priority: %w", index[ev.Type], ev.Type, err)
			}
			p = v
		}
		n, err := priorityValue(p)
		if err != nil {
			return 0, fmt.Errorf("wait event[%d] %s: priority: %w", index[ev.Type], ev.Type, err)
		}
		return n, nil
	}
}

// batchForm is the only form of a wait's batch, quoted in problems.
const batchForm = "batch: {max: <n>, quiet: <duration>, max_delay: <duration>}"

// validateBatch checks the batch key: max, and quiet with max_delay.
func validateBatch(spec core.NodeSpec, hasEvents bool) []core.Problem {
	m, ok := spec.Attrs["batch"].(map[string]any)
	if !ok {
		return []core.Problem{problem(spec, "batch", "batch must be a mapping: %s", batchForm)}
	}
	var probs []core.Problem
	if !hasEvents {
		probs = append(probs, problem(spec, "batch", "batch needs a non-empty event list"))
	}
	for _, k := range sortedKeys(m) {
		if k != "max" && k != "quiet" && k != "max_delay" {
			probs = append(probs, problem(spec, "batch", "batch: unknown key %q (max, quiet, max_delay)", k))
		}
	}
	if _, has := m["max"]; !has {
		probs = append(probs, problem(spec, "batch", "batch.max is required"))
	} else if n, ok := m["max"].(float64); !ok || n < 1 || n != float64(int(n)) {
		probs = append(probs, problem(spec, "batch", "batch.max must be a positive integer"))
	}
	var durs [2]time.Duration
	valid := [2]bool{}
	for i, k := range []string{"quiet", "max_delay"} {
		v, has := m[k]
		if !has {
			continue
		}
		s, _ := v.(string)
		d, err := parseDuration(s)
		if s == "" || err != nil || strings.Contains(s, "{{") {
			probs = append(probs, problem(spec, "batch", "batch.%s must be a positive static duration (e.g. 30s, 5m)", k))
			continue
		}
		durs[i], valid[i] = d, true
	}
	_, hasQuiet := m["quiet"]
	_, hasDelay := m["max_delay"]
	switch {
	case hasQuiet != hasDelay:
		probs = append(probs, problem(spec, "batch", "batch.quiet and batch.max_delay are given together"))
	case valid[0] && valid[1] && durs[1] < durs[0]:
		probs = append(probs, problem(spec, "batch", "batch.max_delay must not be less than batch.quiet"))
	}
	return probs
}

// parseBatch returns the settings of a validated batch key.
func parseBatch(v any) *core.WaitBatch {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	n, _ := m["max"].(float64)
	b := &core.WaitBatch{Max: int(n)}
	if s, ok := m["quiet"].(string); ok {
		b.Quiet, _ = parseDuration(s)
	}
	if s, ok := m["max_delay"].(string); ok {
		b.MaxDelay, _ = parseDuration(s)
	}
	return b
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
		RunStartedAt:   x.RunStartedAt,
		Batch:          parseBatch(spec.Attrs["batch"]),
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
		d, err := ParseRenderedDuration(rendered)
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
	if entries := eventEntries(spec.Attrs["event"]); len(entries) > 0 {
		req.Priority = priorityFunc(ctx, x, entries)
		filters := make([]any, 0, len(entries))
		for _, e := range entries {
			f := map[string]any{"type": e["type"]}
			if m, ok := e["match"]; ok {
				f["match"] = m
			}
			filters = append(filters, f)
		}
		if err := x.Durable.Step(ctx, x.Prefix+"/match", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, x.Env, any(filters))
			if err != nil {
				return nil, fmt.Errorf("render event: %w", err)
			}
			return v, nil
		}, &rendered); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
		for _, e := range rendered {
			req.Events = append(req.Events, core.EventFilter{Type: e.Type, Match: e.Match, Whole: e.Type == core.EventAsyncFinished})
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
	out, err := eventMap(res.Event)
	if err != nil {
		return core.Outcome{}, err
	}
	taken := res.Events
	if len(taken) == 0 {
		taken = []core.Event{res.Event}
	} else {
		list := make([]any, 0, len(taken))
		for _, e := range taken {
			m, err := eventMap(e)
			if err != nil {
				return core.Outcome{}, err
			}
			list = append(list, m)
		}
		out["events"] = list
	}
	ev := taken[len(taken)-1]
	oc := core.Outcome{Port: port, Output: out, Event: &ev, Events: slices.Clone(res.Events), Leftover: res.Leftover, Waited: waited}
	for _, e := range eventEntries(spec.Attrs["event"]) {
		set, ok := e["set"].(map[string]any)
		if t, _ := e["type"].(string); !ok || len(set) == 0 || t != port {
			continue
		}
		var vars map[string]any
		if err := x.Durable.Step(ctx, x.Prefix+"/set", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, withScope(x.Env, map[string]any{"event": out}), any(set))
			if err != nil {
				return nil, fmt.Errorf("render set: %w", err)
			}
			return v, nil
		}, &vars); err != nil {
			oc.Port = PortFailed
			oc.Output = map[string]any{"error": fmt.Sprintf("node %s: %v", spec.ID, err)}
			return oc, nil
		}
		oc.Vars = vars
	}
	return oc, nil
}

// eventMap is the JSON form of an event, as the output of a wait.
func eventMap(ev core.Event) (map[string]any, error) {
	b, err := json.Marshal(ev)
	if err != nil {
		return nil, fmt.Errorf("encode event: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("decode event: %w", err)
	}
	return out, nil
}

// Hermetic reports that Execute of the wait node type touches only the engine's own boundaries.
func (Wait) Hermetic() bool { return true }
