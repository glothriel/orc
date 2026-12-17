package nodes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"

	"orc/internal/core"
)

// PortStarted is the port of the async node: the child workflow run started.
const PortStarted = "started"

// Ids of the nodes of the one-node workflow of an inline async node.
const (
	asyncEndSuccess = "async_success"
	asyncEndFailed  = "async_failed"
)

// Async starts one node (inline) or a workflow in a child workflow run and
// goes on; the result comes back as the event async.finished.
type Async struct {
	defs  core.WorkflowStore
	types core.Lookup[core.NodeType]
}

// NewAsync returns the async node type.
func NewAsync(defs core.WorkflowStore, types core.Lookup[core.NodeType]) *Async {
	return &Async{defs: defs, types: types}
}

func asyncDef() core.NodeDef {
	return core.NodeDef{
		Type:    "async",
		Summary: "Starts one node or a workflow in a child workflow run and goes on at once; the result comes back as the event `async.finished`.",
		Where:   whereControlPlane,
		Keys: []core.Key{
			{Name: "node", Kind: core.KindMap, Meaning: "the inner node: `type` plus the keys of that type; it runs read-only in a snapshot of the parent's branch; exactly one of `node` and `run`"},
			{Name: "run", Kind: core.KindString, Meaning: "name of the workflow the child runs; it must exist; exactly one of `node` and `run`"},
			{Name: "with", Kind: core.KindMap, Templated: true, Default: "{}", Meaning: "the child's `input`; only with `run`"},
			{Name: "concurrency", Kind: core.KindMap, Meaning: "limits the children of this node within one workflow run: `max` (integer >= 1, required) and `on_limit` (`queue`, the default, or `cancel`, which needs `max: 1`); without it children are not limited"},
		},
		Ports: []core.Port{
			{Name: PortStarted, When: "the child workflow run started"},
			{Name: PortFailed, When: "the child could not be started"},
		},
		Outputs: []core.Field{
			{Name: "workflow_run_id", Type: "string", Meaning: "the id of the child workflow run"},
			{Name: "error", Type: "string", Meaning: "on `failed`: why the child could not be started"},
		},
		Prose: func() string { return asyncProse },
	}
}

// Definition returns the definition of the async node type.
func (*Async) Definition() core.NodeDef { return asyncDef() }

// Ports returns the declared ports.
func (*Async) Ports(core.NodeSpec) []string { return portNames(asyncDef()) }

// innerSpec builds the spec of the inner node of `node:`.
func innerSpec(spec core.NodeSpec, inner map[string]any) (core.NodeSpec, []core.Problem) {
	var probs []core.Problem
	out := core.NodeSpec{ID: spec.ID, Line: spec.Line, Lines: spec.Lines, Attrs: map[string]any{}}
	typ, _ := inner["type"].(string)
	if typ == "" {
		probs = append(probs, problem(spec, "node", "node: type is required"))
	}
	out.Type = typ
	for _, k := range sortedKeys(inner) {
		switch k {
		case "type":
		case "on", "budget", "set", "workspace":
			probs = append(probs, problem(spec, "node", "node: key %q is not accepted", k))
		case "sandbox":
			sb, ok := inner[k].(map[string]any)
			if !ok {
				probs = append(probs, problem(spec, "node", "node: sandbox must be a mapping"))
				continue
			}
			if _, ok := sb["image"]; ok {
				probs = append(probs, problem(spec, "node", "node: sandbox.image is not accepted, the child runs in the sandbox of the parent"))
			}
			out.Sandbox = sb
		default:
			out.Attrs[k] = inner[k]
		}
	}
	return out, probs
}

// concurrencyOf parses and checks the `concurrency` key; nil without it.
// The partition is set when runID is not empty.
func concurrencyOf(spec core.NodeSpec, runID string) (*core.Concurrency, []string) {
	raw, ok := spec.Attrs["concurrency"].(map[string]any)
	if !ok {
		return nil, nil
	}
	var msgs []string
	c := &core.Concurrency{OnLimit: core.ConcurrencyQueue}
	for _, k := range sortedKeys(raw) {
		switch k {
		case "max", "on_limit":
		default:
			msgs = append(msgs, fmt.Sprintf("concurrency: unknown key %q", k))
		}
	}
	switch v := raw["max"].(type) {
	case nil:
		msgs = append(msgs, "concurrency: max is required")
	case int:
		c.Max = v
	case int64:
		c.Max = int(v)
	case uint64:
		c.Max = int(v)
	case float64:
		if v != float64(int(v)) {
			msgs = append(msgs, "concurrency: max must be an integer")
		}
		c.Max = int(v)
	default:
		msgs = append(msgs, "concurrency: max must be an integer")
	}
	if raw["max"] != nil {
		if c.Max < 1 {
			msgs = append(msgs, "concurrency: max must be at least 1")
		}
	}
	if v, ok := raw["on_limit"]; ok {
		s, _ := v.(string)
		if s != core.ConcurrencyQueue && s != core.ConcurrencyCancel {
			msgs = append(msgs, fmt.Sprintf("concurrency: on_limit must be %s or %s", core.ConcurrencyQueue, core.ConcurrencyCancel))
		} else {
			c.OnLimit = s
		}
	}
	if c.OnLimit == core.ConcurrencyCancel && c.Max != 1 && c.Max >= 1 {
		msgs = append(msgs, "concurrency: on_limit cancel needs max 1")
	}
	if len(msgs) > 0 {
		return nil, msgs
	}
	c.Partition = runID + "/" + spec.ID
	return c, nil
}

// Validate checks the keys, the inner node and the workflow name.
func (a *Async) Validate(spec core.NodeSpec, vc core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, asyncDef().Keys)
	probs = append(probs, noSandbox(spec)...)
	_, msgs := concurrencyOf(spec, "")
	for _, m := range msgs {
		probs = append(probs, problem(spec, "concurrency", "%s", m))
	}
	inner, hasNode := spec.Attrs["node"].(map[string]any)
	run, hasRun := spec.Attrs["run"].(string)
	_, withNode := spec.Attrs["node"]
	_, withRun := spec.Attrs["run"]
	switch {
	case withNode == withRun:
		probs = append(probs, problem(spec, "", "exactly one of node and run is required"))
	case withNode:
		if _, ok := spec.Attrs["with"]; ok {
			probs = append(probs, problem(spec, "with", "with is only accepted with run"))
		}
	default:
		if spec.Workspace != nil {
			probs = append(probs, problem(spec, "workspace", "workspace is only accepted with node"))
		}
	}
	if hasRun {
		if !vc.WorkflowExists(run) {
			probs = append(probs, problem(spec, "run", "run: workflow %q does not exist", run))
		} else if vc.WorkflowNamesImage(run) {
			probs = append(probs, problem(spec, "run", "run: workflow %q sets sandbox.image, which a child in the sandbox of the parent cannot switch", run))
		}
	}
	if hasNode {
		probs = append(probs, a.validateInner(spec, inner, vc)...)
	}
	return probs
}

func (a *Async) validateInner(spec core.NodeSpec, inner map[string]any, vc core.ValidationContext) []core.Problem {
	is, probs := innerSpec(spec, inner)
	if is.Type == "" {
		return probs
	}
	switch is.Type {
	case "end", "wait", "async":
		return append(probs, problem(spec, "node", "node: type %s is not accepted", is.Type))
	}
	t, ok := a.types.Get(is.Type)
	if !ok {
		return append(probs, problem(spec, "node", "node: unknown type %q", is.Type))
	}
	return append(probs, t.Validate(is, vc)...)
}

// Execute starts the child workflow run.
func (a *Async) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	if run, ok := spec.Attrs["run"].(string); ok {
		return a.executeRun(ctx, x, spec, run)
	}
	return a.executeNode(ctx, x, spec)
}

func (a *Async) childID(x core.ExecContext, spec core.NodeSpec) string {
	return fmt.Sprintf("%s/%s/%d", x.WorkflowRun.WorkflowRunID, spec.ID, x.Number)
}

func (a *Async) concurrency(x core.ExecContext, spec core.NodeSpec) (*core.Concurrency, error) {
	c, msgs := concurrencyOf(spec, x.WorkflowRun.WorkflowRunID)
	if len(msgs) > 0 {
		return nil, fmt.Errorf("node %s: %s", spec.ID, msgs[0])
	}
	return c, nil
}

func (a *Async) start(ctx context.Context, x core.ExecContext, in core.RunInput) (core.Outcome, error) {
	if c := in.Concurrency; c != nil && c.OnLimit == core.ConcurrencyCancel {
		if x.Displace == nil {
			return core.Outcome{}, fmt.Errorf("node %s: displace is not available", in.ParentNode)
		}
		if err := x.Durable.Step(ctx, x.Prefix+"/displace", func(ctx context.Context) (any, error) {
			return true, x.Displace(ctx, in.ParentNode, x.Number, in.WorkflowRunID)
		}, new(bool)); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", in.ParentNode, err)
		}
	}
	if err := x.Durable.StartChild(ctx, in); err != nil {
		return core.Outcome{}, fmt.Errorf("start child %s: %w", in.WorkflowRunID, err)
	}
	return core.Outcome{Port: PortStarted, Output: map[string]any{"workflow_run_id": in.WorkflowRunID}}, nil
}

func (a *Async) executeRun(ctx context.Context, x core.ExecContext, spec core.NodeSpec, run string) (core.Outcome, error) {
	type resolved struct {
		Hash string
		With map[string]any
		Err  string
	}
	var res resolved
	if err := x.Durable.Step(ctx, x.Prefix+"/start", func(ctx context.Context) (any, error) {
		def, err := a.defs.Latest(ctx, run)
		if err != nil {
			return resolved{Err: fmt.Sprintf("workflow %q: %v", run, err)}, nil
		}
		with := map[string]any{}
		if w, ok := spec.Attrs["with"]; ok {
			v, err := x.Eval.Render(ctx, x.Env, w)
			if err != nil {
				return resolved{Err: fmt.Sprintf("render with: %v", err)}, nil
			}
			if m, ok := v.(map[string]any); ok {
				with = m
			}
		}
		return resolved{Hash: def.Hash, With: with}, nil
	}, &res); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if res.Err != "" {
		return core.Outcome{Port: PortFailed, Failed: true, Output: map[string]any{"error": res.Err}}, nil
	}
	conc, err := a.concurrency(x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	return a.start(ctx, x, core.RunInput{
		WorkflowRunID: a.childID(x, spec), WorkflowHash: res.Hash, Input: res.With,
		ParentID: x.WorkflowRun.WorkflowRunID, ParentNode: spec.ID, Subject: x.WorkflowRun.Subject,
		SandboxRunID: x.WorkflowRun.SandboxOwner(), Async: true, ParentNodeRun: x.Number,
		Concurrency: conc,
	})
}

func (a *Async) executeNode(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	inner, _ := spec.Attrs["node"].(map[string]any)
	var hash string
	if err := x.Durable.Step(ctx, x.Prefix+"/workflow", func(ctx context.Context) (any, error) {
		return a.store(ctx, x, spec, inner)
	}, &hash); err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	conc, err := a.concurrency(x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	in := core.RunInput{
		WorkflowRunID: a.childID(x, spec), WorkflowHash: hash, Input: x.WorkflowRun.Input,
		ParentID: x.WorkflowRun.WorkflowRunID, ParentNode: spec.ID, Subject: x.WorkflowRun.Subject,
		SandboxRunID: x.WorkflowRun.SandboxOwner(), Async: true, ParentNodeRun: x.Number,
		Inline: true, ResultNode: spec.ID, Scope: scopeOf(x.Env), Concurrency: conc,
	}
	return a.start(ctx, x, in)
}

// scopeOf copies the vars and node outputs of the environment.
func scopeOf(env core.EvalEnv) *core.Scope {
	sc := &core.Scope{}
	if v, ok := env.Scope["vars"].(map[string]any); ok {
		sc.Vars = maps.Clone(v)
	}
	if n, ok := env.Scope["nodes"].(map[string]any); ok {
		sc.Outputs = map[string]map[string]any{}
		for k, v := range n {
			if m, ok := v.(map[string]any); ok {
				sc.Outputs[k] = m
			}
		}
	}
	return sc
}

// store builds and stores the one-node workflow and returns its hash.
func (a *Async) store(ctx context.Context, x core.ExecContext, spec core.NodeSpec, inner map[string]any) (string, error) {
	is, probs := innerSpec(spec, inner)
	if len(probs) > 0 {
		return "", fmt.Errorf("%s", probs[0].Message)
	}
	t, ok := a.types.Get(is.Type)
	if !ok {
		return "", fmt.Errorf("unknown node type %q", is.Type)
	}
	ws := mergeWorkspace(x.Workflow.Workspace, spec.Workspace)
	ws["mode"] = "snapshot"
	is.On = map[string]string{}
	for _, p := range t.Ports(is) {
		if p == PortFailed || p == "exhausted" {
			is.On[p] = asyncEndFailed
		} else {
			is.On[p] = asyncEndSuccess
		}
	}
	def := core.Workflow{
		Name: x.Workflow.Name + "/" + spec.ID, Version: x.Workflow.Version,
		Defaults: x.Workflow.Defaults, Skills: x.Workflow.Skills,
		Workspace: ws, Files: x.Workflow.Files,
		Nodes: []core.NodeSpec{
			is,
			{ID: asyncEndSuccess, Type: "end", Attrs: map[string]any{"status": string(core.WorkflowRunSuccess)}},
			{ID: asyncEndFailed, Type: "end", Attrs: map[string]any{"status": string(core.WorkflowRunFailed)}},
		},
	}
	b, err := json.Marshal(def)
	if err != nil {
		return "", fmt.Errorf("hash workflow: %w", err)
	}
	sum := sha256.Sum256(append([]byte(x.Workflow.Hash+"\x00"), b...))
	def.Hash = hex.EncodeToString(sum[:])
	if err := a.defs.Put(ctx, def); err != nil {
		return "", fmt.Errorf("store workflow: %w", err)
	}
	return def.Hash, nil
}

// Hermetic reports that Execute of the async node type touches only the engine's own boundaries.
func (*Async) Hermetic() bool { return true }
