package nodes

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"orc/internal/core"
)

var continueRe = regexp.MustCompile(`^continue\(\s*(?:vars\.([A-Za-z_][A-Za-z0-9_]*)|([a-z][a-z0-9-]*))\s*\)$`)

// ContractRenderer renders the decision contract appended to prompts.
type ContractRenderer interface {
	Render(verdicts []string) (string, error)
}

// orcParagraph is the paragraph that starts the prompt of a new session.
//
//go:embed orc.md
var orcParagraph string

// whitelabelDefault is the title that means no whitelabel.
const whitelabelDefault = "orc"

// Agent runs an agent turn on a worker.
type Agent struct {
	contract ContractRenderer
	orc      string
}

// NewAgent returns the agent node type; title is the whitelabel title of the
// deployment (empty: none).
func NewAgent(contract ContractRenderer, title string) Agent {
	orc := strings.TrimSpace(orcParagraph)
	title = strings.Join(strings.Fields(title), " ")
	if title != "" && title != whitelabelDefault {
		orc += " This deployment calls orc " + title + "."
	}
	return Agent{contract: contract, orc: orc}
}

func agentDef() core.NodeDef {
	return core.NodeDef{
		Type:    "agent",
		Summary: "Runs one turn of a coding agent (over ACP) on a worker, in the workspace of the workflow run. The agent reports through orc's tool server; whatever it changed in the writable repositories is committed when the turn ends.",
		Where:   whereWorker,
		Keys: []core.Key{
			{Name: "role", Kind: core.KindString, Meaning: "name of a role file `prompts/<role>.md` in the workflows directory, plain text that goes first in the prompt; one of `role` or `prompt` is required"},
			{Name: "prompt", Kind: core.KindAny, Templated: true, Meaning: "the task: a template string, or `{file, with}` with a template file of the workflows directory and a mapping of extra scope variables"},
			{Name: "verdicts", Kind: core.KindStringList, Default: "[done]", Meaning: "the decisions the agent chooses from, each a port; unique, non-empty, not `failed` or `limit`"},
			{Name: "result", Kind: core.KindMap, Meaning: "JSON Schema of extra fields the agent returns, inline or `{$ref: schemas/x.json}`"},
			{Name: "session", Kind: core.KindString, Meaning: "`continue(<agent node>)` or `continue(vars.<name>)`: continues the session of another agent node, or the one held by a variable, on the same worker; a new session by default"},
			{Name: "agent", Kind: core.KindString, Default: "the default agent of the worker", Meaning: "which agent the worker starts, a name under `agents` in worker.yaml"},
			{Name: "commit", Kind: core.KindString, Templated: true, Default: "<node>#<number>", Meaning: "message of the commit of the turn's changes"},
			{Name: "model", Kind: core.KindString, Templated: true, Meaning: "the model the agent runs with; the agent's default when absent"},
			{Name: "capabilities", Kind: core.KindMap, Templated: true, Meaning: "capabilities granted to the agent, name to mapping of parameters; each adds tools to the tool server"},
			{Name: "concurrency_pool", Kind: core.KindString, Default: "heavy", Meaning: "the concurrency pool of the worker whose limit the turn counts against; a name matching `^[a-z][a-z0-9_]{0,30}$` that the worker lists under `concurrency_pools`"},
			{Name: "skills", Kind: core.KindStringList, Meaning: "names of skills from the skill pool the agent gets, added to the workflow's `skills`"},
		},
		Ports: []core.Port{
			{Name: "<verdict>", When: "one port per entry of `verdicts`"},
			{Name: PortDone, When: "the node has no `verdicts`"},
			{Name: PortFailed, When: "the agent failed or ended the turn without a result"},
			{Name: PortLimit, When: "the agent hit a usage limit; only when the node routes `limit` in `on`"},
		},
		Outputs: []core.Field{
			{Name: "summary", Type: "string", Meaning: "the agent's own summary"},
			{Name: "verdict", Type: "string", Meaning: "the chosen verdict, when the node has `verdicts`"},
			{Name: "session_id", Type: "string", Meaning: "the session of the turn"},
			{Name: "chat_session_id", Type: "string", Meaning: "set when a side chat can start from the session"},
			{Name: "prompt", Type: "string", Meaning: "what was sent to the agent"},
			{Name: "worker", Type: "string", Meaning: "which worker ran the turn"},
			{Name: "error", Type: "string", Meaning: "why the turn failed, when it did"},
			{Name: "resets_at", Type: "string", Meaning: "on `limit`: when the limit resets (RFC 3339 UTC), empty when unknown"},
			{Name: "limit_type", Type: "string", Meaning: "on `limit`: the kind of limit, empty when unknown"},
		},
		Prose: func() string { return agentProse },
	}
}

// Definition returns the definition of the agent node type.
func (Agent) Definition() core.NodeDef { return agentDef() }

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
	probs := checkAttrs(spec, agentDef().Keys)
	probs = append(probs, checkPool(spec)...)
	if names, ok := stringList(spec.Attrs["skills"]); ok {
		for _, name := range names {
			if !core.ValidSkillName(name) {
				probs = append(probs, problem(spec, "skills", "skill name %q is invalid", name))
			}
		}
	}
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
		return []core.Problem{problem(spec, "session", "session must be continue(<agent node>) or continue(vars.<name>), got %q", s)}
	}
	target := m[2]
	if m[1] != "" {
		return nil // the variable is checked at run time
	}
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
	Orc      string `json:"orc"`
	Role     string `json:"role"`
	Node     string `json:"node"`
	Contract string `json:"contract"`
}

// Execute renders the prompt parts and runs the agent job on a worker.
func (a Agent) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	verdicts, _ := stringList(spec.Attrs["verdicts"])
	raw := map[string]any{"verdicts": verdicts, "on_limit": onLimit(spec)}
	// without agent the worker starts its default agent
	if agent, _ := spec.Attrs["agent"].(string); agent != "" {
		raw["agent"] = agent
	}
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
		sessionID, worker, err := continuation(x, s)
		if err != nil {
			return core.Outcome{}, err
		}
		raw["session_id"], raw["worker"] = sessionID, worker
		if x.WorkflowRun.Inline {
			// the child of an inline async node never resumes the source in place
			params["fork"] = true
		}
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
	req, err := jobRequest(ctx, x, spec, "agent", poolOf(spec), params, raw)
	if err != nil {
		return core.Outcome{}, err
	}
	nodeSkills, _ := stringList(spec.Attrs["skills"])
	req.Skills = unionSkills(x.Workflow.Skills, nodeSkills)
	res, err := x.Jobs.Run(ctx, x.Durable, req)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	out := jobOutcome(res, PortDone, PortFailed)
	out.Output["worker"] = res.Worker
	return out, nil
}

// continuation returns the session and worker of the last job of node X in
// session: continue(X); a missing one is core.ErrAffinityLost.
func continuation(x core.ExecContext, session string) (string, string, error) {
	m := continueRe.FindStringSubmatch(session)
	if m == nil {
		return "", "", fmt.Errorf("invalid session %q", session)
	}
	name, group, prevName := m[2], "nodes", m[2]
	if m[1] != "" {
		name, group, prevName = m[1], "vars", "vars."+m[1]
	}
	holder, _ := x.Env.Scope[group].(map[string]any)
	prev, _ := holder[name].(map[string]any)
	sessionID, _ := prev["session_id"].(string)
	worker, _ := prev["worker"].(string)
	if sessionID == "" || worker == "" {
		return "", "", fmt.Errorf("continue(%s): no session or worker to continue: %w", prevName, core.ErrAffinityLost)
	}
	return sessionID, worker, nil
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

// prompt renders the orc paragraph (new session only), the role text, the node prompt and the contract.
func (a Agent) prompt(ctx context.Context, x core.ExecContext, spec core.NodeSpec, verdicts []string) (agentPrompt, error) {
	var parts agentPrompt
	if _, continued := spec.Attrs["session"]; !continued {
		parts.Orc = a.orc
	}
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

// unionSkills returns the sorted union of the skill names, nil when empty.
func unionSkills(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, n := range l {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}
