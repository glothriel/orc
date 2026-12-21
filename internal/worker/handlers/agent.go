package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"orc/internal/core"
)

// NoResultHint explains a missing submit_result.
const NoResultHint = "the agent ended its turn twice without a valid submit_result; " +
	"if the tool was not offered at all, a managed policy such as disableSideloadFlags may have disabled client MCP servers"

// Agent runs one agent turn (plus one reminder) and collects its result.
type Agent struct {
	agent     core.Agents
	sandboxes core.WorkflowRunSandboxes
	results   core.ResultCollector
	tools     ToolLookup
	reminder  string
	base      Base
	access    map[string]map[string]map[string]any
	skills    SkillSet
}

// SkillSet is what the agent handler needs of the worker to load skills.
type SkillSet struct {
	// Names is the selection of worker.yaml.
	Names []string
	// Loader puts the skills in place.
	Loader core.SkillLoader
	// Layout returns the skill layout of an agent, and false when it has none.
	Layout func(agent string) (core.SkillLayout, bool)
}

// ToolLookup returns the tool of a name: nil and no error for a
// name it does not know, an error for one it knows but cannot offer.
type ToolLookup func(name string) (core.Tool, error)

// StaticTools looks names up in m.
func StaticTools(m map[string]core.Tool) ToolLookup {
	return func(name string) (core.Tool, error) { return m[name], nil }
}

// NewAgent returns the agent handler: the agent runs in its workflow run's
// sandbox; tools are the registry a node's tools are looked up
// in; reminder is sent when the first turn ends without a valid result;
// base is what every job is granted; access maps an agent to the proxies it
// may reach, with settings (agents.<name>.sandbox.access).
func NewAgent(agent core.Agents, sandboxes core.WorkflowRunSandboxes, results core.ResultCollector, tools ToolLookup, reminder string, base Base, access map[string]map[string]map[string]any, skills SkillSet) *Agent {
	return &Agent{agent: agent, sandboxes: sandboxes, results: results, tools: tools, reminder: reminder, base: base, access: access, skills: skills}
}

type agentParams struct {
	Agent       string `json:"agent"`
	PromptParts struct {
		Orc      string `json:"orc"`
		Role     string `json:"role"`
		Node     string `json:"node"`
		Contract string `json:"contract"`
	} `json:"prompt_parts"`
	SessionID string `json:"session_id"`
	// Fork opens a new session forked from SessionID instead of resuming it
	Fork          bool            `json:"fork"`
	Verdicts      []string        `json:"verdicts"`
	ResultSchema  json.RawMessage `json:"result_schema"`
	CommitMessage string          `json:"commit_message"`
	// Model is the model to set on the agent; empty keeps its default
	Model string `json:"model"`
	// OnLimit routes an agent limit to the port limit
	OnLimit bool `json:"on_limit"`
	// Tools maps a granted tool's name to its parameters
	Tools map[string]json.RawMessage `json:"tools"`
	// Access is the node's and workflow's proxies with settings, over the agent's
	Access map[string]map[string]any `json:"access"`
}

// mcpTools builds the tools of the granted tools, in the
// order of their names.
func (a *Agent) mcpTools(jobID string, granted map[string]json.RawMessage) ([]core.MCPTool, error) {
	var tools []core.MCPTool
	for _, name := range slices.Sorted(maps.Keys(granted)) {
		c, err := a.tools(name)
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, fmt.Errorf("unknown tool %q", name)
		}
		t, err := c.MCPTools(granted[name])
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", name, err)
		}
		// the tool call tells the CP which job, tool and parameters the
		// request of the tool comes from
		tc := core.ToolCall{Job: jobID, Tool: name, Params: granted[name]}
		for i := range t {
			call := t[i].Call
			t[i].Call = func(ctx context.Context, args json.RawMessage) (string, error) {
				return call(core.WithToolCall(ctx, tc), args)
			}
		}
		tools = append(tools, t...)
	}
	return tools, nil
}

// Access is the proxies the job's grant holds.
func (a *Agent) Access(job core.Job) (map[string]map[string]any, error) {
	p, err := params[agentParams](job)
	if err != nil {
		return nil, err
	}
	return mergeAccess(a.access[a.base.agentName(p.Agent)], p.Access), nil
}

// Handle runs the agent in the workspace.
func (a *Agent) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, sink core.ProgressSink) (core.JobResult, error) {
	p, err := params[agentParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	p.Agent = a.base.agentName(p.Agent)
	rules, err := a.repoRules(ctx, job, ws)
	if err != nil {
		// the workflow run's sandbox is not there: the job fails like an agent
		// that does not start
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: err.Error()}, nil
	}
	var parts []string
	for _, part := range []string{p.PromptParts.Orc, p.PromptParts.Role, rules, p.PromptParts.Node, p.PromptParts.Contract} {
		if strings.TrimSpace(part) != "" {
			parts = append(parts, strings.TrimSpace(part))
		}
	}
	prompt := strings.Join(parts, "\n\n")
	failed := func(err error) (core.JobResult, error) {
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: err.Error(), Output: map[string]any{"prompt": prompt}}, nil
	}

	access, err := a.Access(job)
	if err != nil {
		return core.JobResult{}, err
	}
	sb, grant, err := a.sandboxes.Grant(ctx, job.SandboxOwner(), a.base.access(job.ID, ws, access))
	if err != nil {
		return failed(err)
	}
	defer sb.Revoke(grant.Token)
	emitGrant(ctx, sink, access, sortedNames(p.Tools))
	tools, err := a.mcpTools(job.ID, p.Tools)
	if err != nil {
		return failed(err)
	}
	effects := &core.EffectLog{}
	for i := range tools {
		call := tools[i].Call
		tools[i].Call = func(ctx context.Context, args json.RawMessage) (string, error) {
			return call(core.WithEffectLog(ctx, effects), args)
		}
	}
	if err := a.results.Expect(ctx, job.ID, core.ResultContract{Verdicts: p.Verdicts, ResultSchema: p.ResultSchema, Tools: tools}); err != nil {
		if errors.Is(err, core.ErrInvalidTools) {
			return failed(err)
		}
		return core.JobResult{}, fmt.Errorf("expect result: %w", err)
	}
	defer a.results.Forget(job.ID)
	cleanup, err := a.applySkills(ctx, job, ws, p.Agent)
	if err != nil {
		return failed(err)
	}
	defer cleanup()
	spec := core.AgentSpec{Agent: p.Agent, Sandbox: sb, Cwd: ws.Path, Env: agentEnv(grant, ws), SessionID: p.SessionID, Model: p.Model, MCP: []core.MCPServer{orcMCP(grant)}}
	if p.Fork && p.SessionID != "" {
		spec.SessionID, spec.ForkFrom = "", p.SessionID
	}
	session, err := a.agent.Open(ctx, spec)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = session.Close() }()
	if err := session.Prompt(ctx, prompt, sink); err != nil {
		return a.promptError(ctx, err, p, session, prompt, effects, sink)
	}
	res, ok := a.results.Take(job.ID)
	if !ok {
		_ = sink.Emit(ctx, "reminder", map[string]any{"text": a.reminder})
		if err := session.Prompt(ctx, a.reminder, sink); err != nil {
			return a.promptError(ctx, err, p, session, prompt, effects, sink)
		}
		res, ok = a.results.Take(job.ID)
	}
	own := map[string]any{"session_id": session.ID(), "prompt": prompt}
	// a frozen copy of the session as of this run, for side chats; a failed
	// fork does not fail the job
	if snap, err := session.Snapshot(ctx); err != nil {
		_ = sink.Emit(ctx, "snapshot_error", map[string]any{"error": err.Error()})
	} else if snap != "" {
		own["chat_session_id"] = snap
	}
	withEffects(own, effects)
	output := maps.Clone(own)
	if !ok {
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: fmt.Sprintf("%v: %s", core.ErrNoResult, NoResultHint), Output: output}, nil
	}
	if err := a.commit(ctx, job, ws, p.CommitMessage); err != nil {
		return core.JobResult{}, err
	}
	// the result fields first: orc's own fields (core.ReservedResultFields)
	// always win
	for k, v := range res.Fields {
		output[k] = v
	}
	maps.Copy(output, own)
	output["summary"] = res.Summary
	port := "done"
	if res.Verdict != "" {
		output["verdict"] = res.Verdict
		port = res.Verdict
	}
	return core.JobResult{Status: core.JobOK, Port: port, Output: output}, nil
}

// withEffects adds the effects the tools recorded under effects, if any.
func withEffects(output map[string]any, log *core.EffectLog) {
	if e := log.Effects(); len(e) > 0 {
		output["effects"] = e
	}
}

// promptError turns a failed prompt into the job's outcome: with on_limit a
// limit leaves through the port limit (nothing is committed), anything else
// fails the job, with the session id.
func (a *Agent) promptError(ctx context.Context, err error, p agentParams, session core.AgentSession, prompt string, effects *core.EffectLog, sink core.ProgressSink) (core.JobResult, error) {
	var limit *core.RateLimitError
	if !p.OnLimit || !errors.As(err, &limit) {
		// the session was opened: its id goes with the failure, so that a later
		// agent can continue it
		output := map[string]any{"session_id": session.ID(), "prompt": prompt}
		withEffects(output, effects)
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: err.Error(), Output: output}, nil
	}
	resetsAt := ""
	if !limit.ResetsAt.IsZero() {
		resetsAt = limit.ResetsAt.UTC().Format(time.RFC3339)
	}
	_ = sink.Emit(ctx, "rate_limit", map[string]any{"resets_at": resetsAt, "limit_type": limit.Type})
	output := map[string]any{
		"resets_at": resetsAt, "limit_type": limit.Type, "session_id": session.ID(), "prompt": prompt,
	}
	withEffects(output, effects)
	return core.JobResult{Status: core.JobOK, Port: "limit", Output: output}, nil
}

// commit commits and pushes what the agent changed in the writable
// repositories (the worker's own commands, allowed to push their
// branches).
func (a *Agent) commit(ctx context.Context, job core.Job, ws core.WorkspaceDir, message string) error {
	exec, done, err := jobExec(ctx, a.sandboxes, a.base, job, ws, true, nil)
	if err != nil {
		return err
	}
	defer done()
	for _, r := range ws.Repos {
		if r.ReadOnly {
			continue
		}
		// a rebase stopped on a conflict: the agent resolved files, the
		// workflow's git.rebase continues it (a commit here would not)
		rebasing, err := rebaseInProgress(ctx, exec, r.Path)
		if err != nil {
			return err
		}
		if rebasing {
			continue
		}
		d, err := dirty(ctx, exec, r.Path)
		if err != nil {
			return err
		}
		if d {
			if _, err := CommitAndPush(ctx, exec, r.Path, message, false); err != nil {
				return fmt.Errorf("%s: %w", r.Repo, err)
			}
		}
	}
	return nil
}

// repoRules reads the rules file of every repository on a branch (the
// repositories the workflow run works in; base checkouts are only context).
// Several are headed with their repository.
func (a *Agent) repoRules(ctx context.Context, job core.Job, ws core.WorkspaceDir) (string, error) {
	var parts []string
	var onBranch int
	for _, r := range ws.Repos {
		if r.Branch != "" {
			onBranch++
		}
	}
	if onBranch == 0 {
		return "", nil
	}
	exec, done, err := jobExec(ctx, a.sandboxes, a.base, job, ws, false, nil)
	if err != nil {
		return "", err
	}
	defer done()
	for _, r := range ws.Repos {
		if r.Branch == "" || r.Manifest.Rules == "" {
			continue
		}
		text, _, err := core.ReadFile(ctx, exec, path.Join(r.Path, r.Manifest.Rules))
		if err != nil {
			return "", fmt.Errorf("rules of %s: %w", r.Repo, err)
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if onBranch > 1 {
			parts = append(parts, fmt.Sprintf("Rules of %s (%s/):\n\n%s", r.Repo, path.Base(r.Path), strings.TrimSpace(text)))
		} else {
			parts = append(parts, strings.TrimSpace(text))
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

// applySkills puts the selected skills in place for the agent and returns the
// cleanup that removes them. Nothing happens when no skill is selected.
func (a *Agent) applySkills(ctx context.Context, job core.Job, ws core.WorkspaceDir, agent string) (func(), error) {
	noop := func() {}
	selected := len(job.SkillNames) > 0 || len(a.skills.Names) > 0
	for _, r := range ws.Repos {
		if r.Branch != "" && len(r.Manifest.Skills) > 0 {
			selected = true
		}
	}
	if !selected {
		return noop, nil
	}
	var layout core.SkillLayout
	var ok bool
	if a.skills.Layout != nil {
		layout, ok = a.skills.Layout(agent)
	}
	if !ok {
		return noop, fmt.Errorf("skills: agent %q has no skill layout", agent)
	}
	exec, done, err := jobExec(ctx, a.sandboxes, a.base, job, ws, false, nil)
	if err != nil {
		return noop, err
	}
	clean, err := a.skills.Loader.Load(ctx, exec, core.SkillLoad{Layout: layout, Dir: ws.Path, Workspace: ws, JobID: job.ID,
		Names: job.SkillNames, Skills: job.Skills})
	if err != nil {
		done()
		return noop, fmt.Errorf("skills: %w", err)
	}
	return func() {
		_ = clean(context.WithoutCancel(ctx))
		done()
	}, nil
}
