package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"orc/internal/core"
)

// ChatTools serves send_to_workflow to chat agents (result.Collector).
type ChatTools interface {
	// ExpectChat serves the job's tool until Forget (see
	// core.ResultCollector).
	ExpectChat(ctx context.Context, jobID string, send func(ctx context.Context, text string) (string, error)) error
	Forget(jobID string)
}

// FeedbackSender asks the control plane to send a chat's feedback to its
// workflow (worker.Worker).
type FeedbackSender interface {
	SendFeedback(ctx context.Context, jobID, text string) (string, error)
}

// ChatSnapshots prepares the read-only working directory of a chat
// (workspace.Git).
type ChatSnapshots interface {
	ChatSnapshot(ctx context.Context, sandboxRunID, workflowRunID, chatID string, ref core.WorkspaceRef) (core.WorkspaceDir, error)
}

// Chat runs one turn of a side chat (agent.chat): the first turn forks
// the run's snapshot session, later turns load the chat's own session.
// Nothing is committed; the agent may send feedback to the workflow.
type Chat struct {
	agent     core.Agents
	sandboxes core.WorkflowRunSandboxes
	tools     ChatTools
	snaps     ChatSnapshots
	feedback  FeedbackSender
	base      Base
	access    map[string]map[string]map[string]any
}

// NewChat returns the agent.chat handler; the agent runs in the
// workflow run's sandbox; access maps an agent to the proxies it may reach, with settings.
func NewChat(agent core.Agents, sandboxes core.WorkflowRunSandboxes, tools ChatTools, snaps ChatSnapshots, feedback FeedbackSender, base Base, access map[string]map[string]map[string]any) *Chat {
	return &Chat{agent: agent, sandboxes: sandboxes, tools: tools, snaps: snaps, feedback: feedback, base: base, access: access}
}

// ChatParams are the parameters of an agent.chat job.
type ChatParams struct {
	ChatID        string         `json:"chat_id"`
	WorkflowRunID string         `json:"workflow_run_id"`
	Agent         string         `json:"agent"`
	ForkFrom      string         `json:"fork_from,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	Text          string         `json:"text"`
	Number        int            `json:"number"`
	History       []ChatTurn     `json:"history,omitempty"`
	Repos         []core.RepoRef `json:"repos"`
}

// ChatTurn is an earlier message of the chat and the agent's reply, from the
// node run Number; At is an RFC 3339 time.
type ChatTurn struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
	Reply  string `json:"reply"`
	At     string `json:"at"`
}

// Access is the proxies the job's grant holds.
func (c *Chat) Access(job core.Job) (map[string]map[string]any, error) {
	p, err := params[ChatParams](job)
	if err != nil {
		return nil, err
	}
	return mergeAccess(c.access[c.base.agentName(p.Agent)]), nil
}

// Handle runs the turn; the output carries the chat's session_id and the
// agent's reply.
func (c *Chat) Handle(ctx context.Context, job core.Job, _ core.WorkspaceDir, sink core.ProgressSink) (core.JobResult, error) {
	p, err := params[ChatParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	p.Agent = c.base.agentName(p.Agent)
	_ = sink.Emit(ctx, "user_message", map[string]any{"text": p.Text})
	failed := func(err error) (core.JobResult, error) {
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: err.Error()}, nil
	}
	ws, err := c.snaps.ChatSnapshot(ctx, job.SandboxOwner(), p.WorkflowRunID, fmt.Sprintf("%s-%d", p.ChatID, p.Number), core.WorkspaceRef{Repos: p.Repos})
	if err != nil {
		return failed(fmt.Errorf("chat snapshot: %w", err))
	}
	access, err := c.Access(job)
	if err != nil {
		return failed(err)
	}
	sb, grant, err := c.sandboxes.Grant(ctx, job.SandboxOwner(), c.base.access(job.ID, ws, access))
	if err != nil {
		return failed(err)
	}
	defer sb.Revoke(grant.Token)
	emitGrant(ctx, sink, mergeAccess(access), nil)
	if err := c.tools.ExpectChat(ctx, job.ID, func(ctx context.Context, text string) (string, error) {
		return c.feedback.SendFeedback(ctx, job.ID, text)
	}); err != nil {
		return core.JobResult{}, fmt.Errorf("chat tools: %w", err)
	}
	defer c.tools.Forget(job.ID)
	spec := core.AgentSpec{Agent: p.Agent, Sandbox: sb, Cwd: ws.Path, Env: agentEnv(grant, ws), MCP: []core.MCPServer{orcMCP(grant)}}
	prompt := p.Text
	if p.SessionID != "" {
		spec.SessionID = p.SessionID
	} else {
		spec.ForkFrom = p.ForkFrom
		prompt = chatPreamble(ws, p.History, p.Number) + "\n\n" + p.Text
	}
	session, err := c.agent.Open(ctx, spec)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = session.Close() }()
	reply := &replySink{inner: sink}
	if err := session.Prompt(ctx, prompt, reply); err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{"session_id": session.ID(), "reply": reply.text()}}, nil
}

// chatPreamble tells the agent where it is: a side chat on its earlier
// work, in a read-only snapshot, with send_to_workflow for agreed
// feedback. With history, it lists the earlier messages of the chat, which
// the forked session does not know; number is the node run the snapshot
// stands on.
func chatPreamble(ws core.WorkspaceDir, history []ChatTurn, number int) string {
	var b strings.Builder
	b.WriteString("This is a side chat with a human about the work you did above. The workflow goes on without you: " +
		"nothing you change here is committed or pushed.\n")
	fmt.Fprintf(&b, "Your working directory %s is a read-only snapshot of the repositories as they were:", ws.Path)
	for _, r := range ws.Repos {
		at := r.Branch
		if at == "" {
			at = r.Manifest.Base
		}
		fmt.Fprintf(&b, " %s (%s)", r.Repo, at)
	}
	b.WriteString(".\n")
	if len(history) > 0 {
		fmt.Fprintf(&b, "You and the human have talked in this side chat before, when the work was at earlier node runs; the snapshot is now at node run #%d. The earlier messages:\n", number)
		for _, h := range history {
			fmt.Fprintf(&b, "\n[node run #%d, %s]\nThe human wrote: %s\nYou answered: %s\n", h.Number, h.At, h.Text, h.Reply)
		}
		b.WriteString("\n")
	}
	b.WriteString("Answer the human's questions. If they want the workflow to take something into account " +
		"(for example a remark for the next round), agree on the exact text, get their explicit OK, and only then " +
		"call the tool " + core.SendToWorkflowTool + ".\n\nThe human writes:")
	return b.String()
}

// replySink forwards events and keeps the agent's message text.
type replySink struct {
	inner core.ProgressSink
	mu    sync.Mutex
	b     strings.Builder
}

func (r *replySink) Emit(ctx context.Context, kind string, data any) error {
	if kind == "agent_message" {
		var u struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if b, err := json.Marshal(data); err == nil && json.Unmarshal(b, &u) == nil {
			r.mu.Lock()
			r.b.WriteString(u.Content.Text)
			r.mu.Unlock()
		}
	}
	return r.inner.Emit(ctx, kind, data)
}

func (r *replySink) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.String()
}
