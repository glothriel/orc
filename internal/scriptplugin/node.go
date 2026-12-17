package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"orc/internal/core"
	"orc/internal/script"
)

// scriptNode is the core.NodeType over a nodes.<name> export: its params and
// ports are static and its run is one durable step. host is nil in the
// offline contribution, which never executes.
type scriptNode struct {
	p    *scriptPlugin
	n    nodeType
	host *host
}

var _ core.NodeType = (*scriptNode)(nil)

// bare is the node's name in the export.
func (s *scriptNode) bare() string { return strings.TrimPrefix(s.n.full, s.p.name+".") }

// Ports lists the ports the export declares.
func (s *scriptNode) Ports(core.NodeSpec) []string {
	if len(s.n.ports) == 0 {
		return nil
	}
	return append([]string{}, s.n.ports...)
}

// Validate checks the attributes against the params schema. A template
// stands for a value known only at run time, so it is checked then.
func (s *scriptNode) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	attrs := map[string]any{}
	for k, v := range spec.Attrs {
		if str, ok := v.(string); ok && strings.Contains(str, "{{") {
			if p, _ := s.n.params.doc["properties"].(map[string]any)[k].(map[string]any); p != nil && !isType(p, "string") {
				v = placeholder(p)
			}
		}
		attrs[k] = v
	}
	if _, _, err := s.n.params.decode(attrs, nil); err != nil {
		return []core.Problem{{Line: spec.Line, Message: fmt.Sprintf("node %q: %s", spec.ID, firstLine(err))}}
	}
	return nil
}

func firstLine(err error) string {
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return msg
}

// placeholder is a value of the schema's type for a templated attribute.
func placeholder(p map[string]any) any {
	switch {
	case isType(p, "integer"), isType(p, "number"):
		return 0
	case isType(p, "boolean"):
		return false
	case isType(p, "array"):
		return []any{}
	case isType(p, "object"):
		return map[string]any{}
	}
	return ""
}

// def is the node's entry in the definitions.
func (n nodeType) def(plugin string) core.NodeDef {
	summary := n.summary
	if summary == "" {
		summary = "A node of the " + plugin + " script plugin."
	}
	d := core.NodeDef{Type: n.full, Summary: summary, Where: "control plane"}
	props, _ := n.params.doc["properties"].(map[string]any)
	required := map[string]bool{}
	if req, ok := n.params.doc["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				required[name] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		ps, _ := props[k].(map[string]any)
		key := core.Key{Name: k, Kind: core.KindAny, Required: required[k], Templated: true}
		switch {
		case isType(ps, "string"):
			key.Kind = core.KindString
		case isType(ps, "boolean"):
			key.Kind = core.KindBool
		case isType(ps, "object"):
			key.Kind = core.KindMap
		}
		if def, ok := ps["default"]; ok {
			b, _ := json.Marshal(def)
			key.Default = string(b)
		}
		key.Meaning, _ = ps["description"].(string)
		d.Keys = append(d.Keys, key)
	}
	for _, port := range n.ports {
		d.Ports = append(d.Ports, core.Port{Name: port})
	}
	return d
}

// Execute renders the params, then runs run(cfg, params, {fetch}) as one
// durable step and leaves through the port it returns.
func (s *scriptNode) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	if s.host == nil {
		return core.Outcome{}, fmt.Errorf("node %s: the script plugin %s is not built", spec.ID, s.p.name)
	}
	var rendered struct {
		Attrs map[string]any `json:"attrs"`
	}
	if err := x.Durable.Step(ctx, x.Prefix+"/render", func(ctx context.Context) (any, error) {
		v, err := x.Eval.Render(ctx, x.Env, map[string]any{"attrs": spec.Attrs})
		if err != nil {
			return nil, fmt.Errorf("render: %w", err)
		}
		return v, nil
	}, &rendered); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	params, _, err := s.n.params.decode(rendered.Attrs, nil)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: params: %w", spec.ID, err)
	}
	var res struct {
		Port   string         `json:"port"`
		Output map[string]any `json:"output"`
	}
	if err := x.Durable.Step(ctx, x.Prefix+"/run", func(ctx context.Context) (any, error) {
		return s.run(ctx, params)
	}, &res); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if res.Output == nil {
		res.Output = map[string]any{}
	}
	return core.Outcome{Port: res.Port, Output: res.Output}, nil
}

// run calls run(cfg, params, {fetch}) and checks its {port, output}.
func (s *scriptNode) run(ctx context.Context, params map[string]any) (any, error) {
	v, _, err := s.host.invoke(ctx, "nodes", []string{s.bare(), "run"}, func(e *env) []any {
		e.once = true
		return []any{script.ReadOnly(params), map[string]any{"fetch": e.fetchFn()}}
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.n.full, err)
	}
	m, ok := v.(map[string]any)
	if v != nil && !ok {
		return nil, fmt.Errorf("%s: run must return an object {port, output}", s.n.full)
	}
	port, _ := m["port"].(string)
	switch {
	case len(s.n.ports) == 0 && port != "":
		return nil, fmt.Errorf("%s: run returned the port %q, but the node has no ports", s.n.full, port)
	case len(s.n.ports) > 0 && !slices.Contains(s.n.ports, port):
		return nil, fmt.Errorf("%s: run returned the port %q, which is not one of: %s", s.n.full, port, strings.Join(s.n.ports, ", "))
	}
	out, err := eventData(m["output"])
	if err != nil {
		return nil, errors.New(s.n.full + ": output: " + err.Error())
	}
	return map[string]any{"port": port, "output": out}, nil
}
