package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"orc/internal/core"
)

var continueRe = regexp.MustCompile(`^continue\(\s*([a-z][a-z0-9-]*)\s*\)$`)

// ContractRenderer renders the decision contract appended to prompts.
type ContractRenderer interface {
	Render(verdicts []string) (string, error)
}

// DefaultAgent is the agent of nodes without agent.
const DefaultAgent = "claude"

// Agent runs an agent turn on an edge.
type Agent struct {
	contract ContractRenderer
}

// NewAgent returns the agent node type.
func NewAgent(contract ContractRenderer) Agent { return Agent{contract: contract} }

// Ports are the verdicts (or done) plus failed.
func (Agent) Ports(spec core.NodeSpec) []string {
	verdicts, ok := stringList(spec.Attrs["verdicts"])
	if !ok || len(verdicts) == 0 {
		verdicts = []string{PortDone}
	}
	ports := append(verdicts, PortFailed)
	if onLimit(spec) {
		ports = append(ports, PortLimit)
	}
	return ports
}

// Validate checks attributes, referenced files and session continuation.
func (Agent) Validate(spec core.NodeSpec, vc core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{
		{name: "role", kind: kindString},
		{name: "prompt", kind: kindAny},
		{name: "verdicts", kind: kindStringList},
		{name: "result", kind: kindMap},
		{name: "session", kind: kindString},
		{name: "agent", kind: kindString},
		{name: "commit", kind: kindString},
		{name: "model", kind: kindString},
		{name: "capabilities", kind: kindMap},
	})
	if caps, ok := spec.Attrs["capabilities"].(map[string]any); ok {
		for _, name := range sortedKeys(caps) {
			if _, ok := caps[name].(map[string]any); !ok {
				probs = append(probs, problem(spec, "capabilities", "capability %q must be a mapping of parameters", name))
			}
		}
	}
	_, hasRole := spec.Attrs["role"]
	_, hasPrompt := spec.Attrs["prompt"]
	if !hasRole && !hasPrompt {
		probs = append(probs, problem(spec, "", "agent needs role or prompt"))
	}
	if role, ok := spec.Attrs["role"].(string); ok && !fileExists(vc, "prompts/"+role+".md") {
		probs = append(probs, problem(spec, "role", "role file prompts/%s.md does not exist", role))
	}
	probs = append(probs, checkPrompt(spec, vc)...)
	if v, ok := stringList(spec.Attrs["verdicts"]); ok {
		seen := map[string]bool{}
		for _, verdict := range v {
			if verdict == "" || verdict == PortFailed || seen[verdict] {
				probs = append(probs, problem(spec, "verdicts", "verdicts must be unique, non-empty and not %q", PortFailed))
				break
			}
			seen[verdict] = true
			if verdict == PortLimit {
				probs = append(probs, problem(spec, "verdicts", "verdict %q is a reserved port name", PortLimit))
			}
		}
	}
	if r, ok := spec.Attrs["result"].(map[string]any); ok {
		probs = append(probs, checkResult(spec, vc, r)...)
	}
	if s, ok := spec.Attrs["session"].(string); ok {
		probs = append(probs, checkSession(spec, vc, s)...)
	}
	return probs
}

func fileExists(vc core.ValidationContext, path string) bool {
	_, ok := vc.File(path)
	return ok
}

// checkResult checks that the result schema (inline or $ref) exists and
// declares none of core.ReservedResultFields.
func checkResult(spec core.NodeSpec, vc core.ValidationContext, r map[string]any) []core.Problem {
	schema := r
	if ref, ok := r["$ref"].(string); ok {
		src, ok := vc.File(ref)
		if !ok {
			return []core.Problem{problem(spec, "result", "result $ref %s does not exist", ref)}
		}
		if err := json.Unmarshal([]byte(src), &schema); err != nil {
			return []core.Problem{problem(spec, "result", "result $ref %s: %v", ref, err)}
		}
	}
	if bad := core.ReservedFieldsIn(schema); len(bad) > 0 {
		return []core.Problem{problem(spec, "result", "result schema declares fields set by orc: %s", strings.Join(bad, ", "))}
	}
	return nil
}

func checkPrompt(spec core.NodeSpec, vc core.ValidationContext) []core.Problem {
	switch p := spec.Attrs["prompt"].(type) {
	case nil, string:
		return nil
	case map[string]any:
		var probs []core.Problem
		for _, k := range sortedKeys(p) {
			if k != "file" && k != "with" {
				probs = append(probs, problem(spec, "prompt", "unknown prompt key %q", k))
			}
		}
		file, ok := p["file"].(string)
		if !ok {
			return append(probs, problem(spec, "prompt", "prompt.file must be a string"))
		}
		if !fileExists(vc, file) {
			probs = append(probs, problem(spec, "prompt", "prompt file %s does not exist", file))
		}
		if w, ok := p["with"]; ok {
			if _, ok := w.(map[string]any); !ok {
				probs = append(probs, problem(spec, "prompt", "prompt.with must be a mapping"))
			}
		}
		return probs
	default:
		return []core.Problem{problem(spec, "prompt", "prompt must be a string or {file, with}")}
	}
}

func checkSession(spec core.NodeSpec, vc core.ValidationContext, s string) []core.Problem {
	m := continueRe.FindStringSubmatch(s)
	if m == nil {
		return []core.Problem{problem(spec, "session", "session must be continue(<agent node>), got %q", s)}
	}
	target := m[1]
	other, ok := vc.Node(target)
	switch {
	case target == spec.ID:
		return []core.Problem{problem(spec, "session", "continue(%s) must point to another agent node", target)}
	case !ok:
		return []core.Problem{problem(spec, "session", "continue(%s): node does not exist", target)}
	case other.Type != spec.Type:
		return []core.Problem{problem(spec, "session", "continue(%s): node is %s, not agent", target, other.Type)}
	}
	return nil
}

// agentPrompt is the CP-rendered part of an agent job.
type agentPrompt struct {
	Role     string `json:"role"`
	Node     string `json:"node"`
	Contract string `json:"contract"`
}

// Execute renders the prompt parts and runs the agent job on an edge.
func (a Agent) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	verdicts, _ := stringList(spec.Attrs["verdicts"])
	agent, _ := spec.Attrs["agent"].(string)
	if agent == "" {
		agent = DefaultAgent
	}
	raw := map[string]any{"agent": agent, "verdicts": verdicts, "on_limit": onLimit(spec)}
	// commit (templated) is the message of the commit of the turn's changes
	params := map[string]any{}
	if caps, ok := spec.Attrs["capabilities"]; ok {
		params["capabilities"] = caps
	}
	if c, ok := spec.Attrs["commit"]; ok {
		params["commit_message"] = c
	} else {
		raw["commit_message"] = fmt.Sprintf("%s#%d", x.Node, x.Number)
	}
	if m, ok := spec.Attrs["model"]; ok {
		params["model"] = m
	}
	if s, ok := spec.Attrs["session"].(string); ok {
		sessionID, edge, err := continuation(x, s)
		if err != nil {
			return core.Outcome{}, err
		}
		raw["session_id"], raw["edge"] = sessionID, edge
	}
	schema, err := resultSchema(x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	raw["result_schema"] = schema
	var parts agentPrompt
	if err := x.Durable.Step(ctx, x.Prefix+"/prompt", func(ctx context.Context) (any, error) {
		return a.prompt(ctx, x, spec, verdicts)
	}, &parts); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	raw["prompt_parts"] = parts
	req, err := jobRequest(ctx, x, spec, "agent", params, raw)
	if err != nil {
		return core.Outcome{}, err
	}
	res, err := x.Jobs.Run(ctx, x.Durable, req)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	out := jobOutcome(res, PortDone, PortFailed)
	out.Output["edge"] = res.Edge
	return out, nil
}

// continuation returns the session and edge of the last job of node X in
// session: continue(X); a missing one is core.ErrAffinityLost.
func continuation(x core.ExecContext, session string) (string, string, error) {
	m := continueRe.FindStringSubmatch(session)
	if m == nil {
		return "", "", fmt.Errorf("invalid session %q", session)
	}
	nodes, _ := x.Env.Scope["nodes"].(map[string]any)
	prev, _ := nodes[m[1]].(map[string]any)
	sessionID, _ := prev["session_id"].(string)
	edge, _ := prev["edge"].(string)
	if sessionID == "" || edge == "" {
		return "", "", fmt.Errorf("continue(%s): no session or edge to continue: %w", m[1], core.ErrAffinityLost)
	}
	return sessionID, edge, nil
}

// resultSchema returns the inline result schema or the one from $ref.
func resultSchema(x core.ExecContext, spec core.NodeSpec) (any, error) {
	r, ok := spec.Attrs["result"].(map[string]any)
	if !ok {
		return nil, nil
	}
	ref, ok := r["$ref"].(string)
	if !ok {
		return r, nil
	}
	src, ok := x.Workflow.Files[ref]
	if !ok {
		return nil, fmt.Errorf("result $ref %s: %w", ref, core.ErrNotFound)
	}
	var schema any
	if err := json.Unmarshal([]byte(src), &schema); err != nil {
		return nil, fmt.Errorf("result $ref %s: %w", ref, err)
	}
	return schema, nil
}

// prompt renders the role text, the node prompt and the contract.
func (a Agent) prompt(ctx context.Context, x core.ExecContext, spec core.NodeSpec, verdicts []string) (agentPrompt, error) {
	var parts agentPrompt
	if role, ok := spec.Attrs["role"].(string); ok {
		parts.Role = x.Workflow.Files["prompts/"+role+".md"]
	}
	switch p := spec.Attrs["prompt"].(type) {
	case string:
		v, err := x.Eval.Render(ctx, x.Env, p)
		if err != nil {
			return parts, fmt.Errorf("render prompt: %w", err)
		}
		parts.Node = text(v)
	case map[string]any:
		file, _ := p["file"].(string)
		env := x.Env
		if with, ok := p["with"]; ok {
			v, err := x.Eval.Render(ctx, x.Env, with)
			if err != nil {
				return parts, fmt.Errorf("render prompt.with: %w", err)
			}
			extra, _ := v.(map[string]any)
			env = withScope(x.Env, extra)
		}
		v, err := x.Eval.Render(ctx, env, x.Workflow.Files[file])
		if err != nil {
			return parts, fmt.Errorf("render %s: %w", file, err)
		}
		parts.Node = text(v)
	}
	c, err := a.contract.Render(verdicts)
	if err != nil {
		return parts, err
	}
	parts.Contract = c
	return parts, nil
}

// text turns a rendered value into prompt text (JSON for non-strings).
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// PortLimit is the port of an agent node that hit a usage or rate limit; the
// node has it when its `on` routes it.
const PortLimit = "limit"

func onLimit(spec core.NodeSpec) bool {
	_, ok := spec.On[PortLimit]
	return ok
}

// OutputEffects reports the effects the agent's tools recorded.
func (Agent) OutputEffects(output map[string]any) []core.Effect {
	raw, ok := output["effects"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var effects []core.Effect
	if err := json.Unmarshal(b, &effects); err != nil {
		return nil
	}
	return effects
}
