package nodes

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// childRecvTimeout is the Recv timeout of the map scheduler loop.
const childRecvTimeout = 24 * time.Hour

// Values of the sandbox key of map.
const (
	SandboxOwn    = "own"
	SandboxParent = "parent"
)

// WorkflowLookup finds the latest workflow by name.
type WorkflowLookup interface {
	Latest(ctx context.Context, name string) (core.Workflow, error)
}

// Map runs a subflow per element of a runtime list, optionally as a DAG
// (needs) with concurrency limits (total, per group).
type Map struct {
	maps core.MapStore
	defs WorkflowLookup
}

// NewMap returns the map node type.
func NewMap(maps core.MapStore, defs WorkflowLookup) *Map {
	return &Map{maps: maps, defs: defs}
}

func mapDef() core.NodeDef {
	return core.NodeDef{
		Type:    "map",
		Summary: "Starts a child workflow run of another workflow for every element of a list, optionally ordered as a DAG and with concurrency limits, and collects their results.",
		Where:   whereControlPlane,
		Keys: []core.Key{
			{Name: "items", Kind: core.KindAny, Required: true, Templated: true, Meaning: "the elements; a template that renders to a list, e.g. `{{vars.tasks}}`"},
			{Name: "key", Kind: core.KindString, Required: true, Templated: true, Meaning: "unique key per item, a non-empty string or number; the scope has `item`"},
			{Name: "needs", Kind: core.KindString, Templated: true, Meaning: "per item, the list of keys it waits for"},
			{Name: "group", Kind: core.KindString, Templated: true, Meaning: "per item, the group used by `per_group`"},
			{Name: "concurrency", Kind: core.KindMap, Meaning: "`{total, per_group}`, positive integers: at most `total` children at once, at most `per_group` per group; unlimited by default"},
			{Name: "run", Kind: core.KindString, Required: true, Meaning: "name of the workflow each child runs; it must exist"},
			{Name: "with", Kind: core.KindMap, Templated: true, Default: "{}", Meaning: "the child's `input`; the scope has `item` and `needs_results` (outputs of the items it needs, by key)"},
			{Name: "sandbox", Kind: core.KindString, Default: "own", Meaning: "`own` gives every child a sandbox of its own, `parent` runs them in the sandbox of this workflow run's owner; not a template"},
		},
		Ports: []core.Port{
			{Name: PortDone, When: "every item is done"},
			{Name: PortFailed, When: "some item failed or was blocked"},
			{Name: PortInvalid, When: "the items could not be expanded"},
		},
		Outputs: []core.Field{
			{Name: "results", Type: "mapping", Meaning: "key to the output of the child, only for done items"},
			{Name: "failed", Type: "list", Meaning: "the keys of the failed items"},
			{Name: "blocked", Type: "list", Meaning: "the keys that never ran because something they need failed"},
			{Name: "errors", Type: "list", Meaning: "on `invalid`: why the items could not be expanded"},
			{Name: "error", Type: "string", Meaning: "on `invalid`: the errors in one line"},
		},
		Prose: func() string { return mapProse },
	}
}

// Definition returns the definition of the map node type.
func (*Map) Definition() core.NodeDef { return mapDef() }

// Ports returns the declared ports.
func (*Map) Ports(core.NodeSpec) []string { return portNames(mapDef()) }

// Validate checks the attributes and the subflow name.
func (*Map) Validate(spec core.NodeSpec, vc core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, mapDef().Keys)
	if v, ok := spec.Attrs["sandbox"].(string); ok && v != SandboxOwn && v != SandboxParent {
		probs = append(probs, problem(spec, "sandbox", "sandbox must be %q or %q (not templated), got %q", SandboxOwn, SandboxParent, v))
	}
	if run, ok := spec.Attrs["run"].(string); ok && !vc.WorkflowExists(run) {
		probs = append(probs, problem(spec, "run", "run: workflow %q does not exist", run))
	}
	if run, ok := spec.Attrs["run"].(string); ok && spec.Attrs["sandbox"] == SandboxParent && vc.WorkflowNamesImage(run) {
		probs = append(probs, problem(spec, "run", "run: workflow %q sets sandbox.image, which a child with sandbox: parent cannot switch", run))
	}
	if c, ok := spec.Attrs["concurrency"].(map[string]any); ok {
		for _, k := range sortedKeys(c) {
			if k != "total" && k != "per_group" {
				probs = append(probs, problem(spec, "concurrency", "unknown concurrency key %q", k))
				continue
			}
			if n, ok := c[k].(float64); !ok || n < 1 || n != float64(int(n)) {
				probs = append(probs, problem(spec, "concurrency", "concurrency.%s must be a positive integer", k))
			}
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

type expandResult struct {
	Expansion core.MapExpansion
	Errors    []string
}

// Execute expands the items and schedules the children.
func (m *Map) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	var res expandResult
	if err := x.Durable.Step(ctx, x.Prefix+"/expand", func(ctx context.Context) (any, error) {
		return m.expand(ctx, x, spec)
	}, &res); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if len(res.Errors) > 0 {
		errs := make([]any, len(res.Errors))
		for i, e := range res.Errors {
			errs[i] = e
		}
		return core.Outcome{Port: PortInvalid, Failed: true, Output: map[string]any{"errors": errs, "error": strings.Join(res.Errors, "; ")}}, nil
	}
	s := &scheduler{m: m, x: x, spec: spec, exp: res.Expansion, total: 0, perGroup: 0}
	s.limits()
	if err := s.run(ctx); err != nil {
		return core.Outcome{}, err
	}
	return s.outcome(), nil
}

func (m *Map) expand(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (expandResult, error) {
	run, _ := spec.Attrs["run"].(string)
	def, err := m.defs.Latest(ctx, run)
	if err != nil {
		return expandResult{}, fmt.Errorf("workflow %q: %w", run, err)
	}
	rendered, err := x.Eval.Render(ctx, x.Env, spec.Attrs["items"])
	if err != nil {
		return expandResult{}, fmt.Errorf("render items: %w", err)
	}
	list, ok := rendered.([]any)
	if !ok {
		return expandResult{Errors: []string{fmt.Sprintf("items must be a list, got %T", rendered)}}, nil
	}
	exp := core.MapExpansion{WorkflowRunID: x.WorkflowRun.WorkflowRunID, NodeID: spec.ID, Run: run, RunHash: def.Hash}
	var errs []string
	for i, item := range list {
		it, ierrs, err := renderItem(ctx, x, spec, item)
		if err != nil {
			return expandResult{}, fmt.Errorf("item %d: %w", i, err)
		}
		for _, e := range ierrs {
			errs = append(errs, fmt.Sprintf("item %d: %s", i, e))
		}
		exp.Items = append(exp.Items, it)
	}
	errs = append(errs, checkGraph(exp.Items)...)
	if len(errs) > 0 {
		return expandResult{Errors: errs}, nil
	}
	prev, err := m.maps.Get(ctx, exp.WorkflowRunID, exp.NodeID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return expandResult{}, fmt.Errorf("load expansion: %w", err)
	}
	merge(&exp, prev)
	if err := m.maps.Upsert(ctx, exp); err != nil {
		return expandResult{}, fmt.Errorf("save expansion: %w", err)
	}
	return expandResult{Expansion: exp}, nil
}

func renderItem(ctx context.Context, x core.ExecContext, spec core.NodeSpec, item any) (core.MapItem, []string, error) {
	env := withScope(x.Env, map[string]any{"item": item})
	it := core.MapItem{Item: item, Status: core.MapItemPending}
	var errs []string
	key, err := x.Eval.Render(ctx, env, spec.Attrs["key"])
	if err != nil {
		return it, nil, fmt.Errorf("render key: %w", err)
	}
	it.Key = scalarString(key)
	if it.Key == "" {
		errs = append(errs, fmt.Sprintf("key must be a non-empty string or number, got %v", key))
	}
	if t, ok := spec.Attrs["needs"]; ok {
		v, err := x.Eval.Render(ctx, env, t)
		if err != nil {
			return it, nil, fmt.Errorf("render needs: %w", err)
		}
		if v != nil {
			list, ok := v.([]any)
			if !ok {
				errs = append(errs, fmt.Sprintf("needs must be a list, got %T", v))
			}
			for _, n := range list {
				it.Needs = append(it.Needs, scalarString(n))
			}
		}
	}
	if t, ok := spec.Attrs["group"]; ok {
		v, err := x.Eval.Render(ctx, env, t)
		if err != nil {
			return it, nil, fmt.Errorf("render group: %w", err)
		}
		it.Group = scalarString(v)
	}
	return it, errs, nil
}

func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

// checkGraph validates unique keys, known needs and the absence of cycles.
func checkGraph(items []core.MapItem) []string {
	var errs []string
	idx := map[string]int{}
	for i, it := range items {
		if it.Key == "" {
			continue
		}
		if _, dup := idx[it.Key]; dup {
			errs = append(errs, fmt.Sprintf("duplicate key %q", it.Key))
			continue
		}
		idx[it.Key] = i
	}
	for _, it := range items {
		for _, n := range it.Needs {
			if _, ok := idx[n]; !ok {
				errs = append(errs, fmt.Sprintf("item %q needs unknown key %q", it.Key, n))
			}
		}
	}
	if len(errs) > 0 {
		return errs
	}
	const (
		white = iota
		grey
		black
	)
	color := make([]int, len(items))
	var cycle string
	var visit func(i int) bool
	visit = func(i int) bool {
		color[i] = grey
		for _, n := range items[i].Needs {
			j := idx[n]
			if color[j] == grey {
				cycle = fmt.Sprintf("needs cycle through %q and %q", items[i].Key, n)
				return true
			}
			if color[j] == white && visit(j) {
				return true
			}
		}
		color[i] = black
		return false
	}
	for i := range items {
		if color[i] == white && visit(i) {
			return []string{cycle}
		}
	}
	return nil
}

// merge keeps done items of a previous expansion and the attempt counter
// of the others.
func merge(exp *core.MapExpansion, prev core.MapExpansion) {
	old := map[string]core.MapItem{}
	for _, it := range prev.Items {
		old[it.Key] = it
	}
	for i, it := range exp.Items {
		p, ok := old[it.Key]
		if !ok {
			continue
		}
		if p.Status == core.MapItemDone {
			it.Status, it.Output, it.ChildID = p.Status, p.Output, p.ChildID
		}
		it.Attempt = p.Attempt
		exp.Items[i] = it
	}
}

func withScope(env core.EvalEnv, extra map[string]any) core.EvalEnv {
	scope := make(map[string]any, len(env.Scope)+len(extra))
	for k, v := range env.Scope {
		scope[k] = v
	}
	for k, v := range extra {
		scope[k] = v
	}
	return core.EvalEnv{Lib: env.Lib, Scope: scope}
}

// Hermetic reports that Execute of the map node type touches only the engine's own boundaries.
func (*Map) Hermetic() bool { return true }
