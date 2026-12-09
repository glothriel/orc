package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// Script runs a JS function body returning {port, vars?, output?}.
type Script struct{}

// NewScript returns the script node type.
func NewScript() Script { return Script{} }

// Ports are the keys of on plus failed.
func (Script) Ports(spec core.NodeSpec) []string {
	ports := []string{PortFailed}
	for _, k := range sortedKeys(spec.On) {
		if k != PortFailed {
			ports = append(ports, k)
		}
	}
	return ports
}

// Validate checks and compiles code.
func (Script) Validate(spec core.NodeSpec, vc core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "code", kind: kindString, required: true}})
	if code, ok := spec.Attrs["code"].(string); ok {
		probs = append(probs, vc.Script(spec, "code", code)...)
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute runs the script in a durable step.
func (Script) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	code, _ := spec.Attrs["code"].(string)
	var res any
	if err := x.Durable.Step(ctx, x.Prefix+"/script", func(ctx context.Context) (any, error) {
		v, err := x.Eval.Script(ctx, x.Env, code)
		if err != nil {
			return nil, fmt.Errorf("script: %w", err)
		}
		return v, nil
	}, &res); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		return core.Outcome{}, fmt.Errorf("script must return an object {port, vars?, output?}, got %T", res)
	}
	port, ok := m["port"].(string)
	if !ok || port == "" {
		return core.Outcome{}, fmt.Errorf("script result has no string port")
	}
	if _, ok := spec.On[port]; !ok {
		return core.Outcome{}, fmt.Errorf("script returned port %q, which is not in on", port)
	}
	out := core.Outcome{Port: port, Output: map[string]any{"output": m["output"]}}
	if v, ok := m["vars"]; ok && v != nil {
		vars, ok := v.(map[string]any)
		if !ok {
			return core.Outcome{}, fmt.Errorf("script vars must be an object, got %T", v)
		}
		out.Vars = vars
	}
	return out, nil
}
