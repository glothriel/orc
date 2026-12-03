package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"

	"orc/internal/core"
)

// ChatTools serves send_to_workflow to chat agents (result.Collector).
type ChatTools interface {
	// ExpectChat serves the job's tool on lis (see core.ResultCollector).
	ExpectChat(ctx context.Context, jobID string, send func(ctx context.Context, text string) (string, error), lis net.Listener, addr string) (core.MCPServer, error)
	Forget(jobID string)
}

// FeedbackSender asks the control plane to send a chat's feedback to its
// workflow (edge.Edge).
type FeedbackSender interface {
	SendFeedback(ctx context.Context, jobID, text string) (string, error)
}

// ChatSnapshots prepares the read-only working directory of a chat
// (workspace.Git); notes say what differs from the chatted run.
type ChatSnapshots interface {
	ChatSnapshot(ctx context.Context, instanceID, chatID string, ref core.WorkspaceRef) (core.WorkspaceDir, []string, error)
}

// Chat runs one turn of a side chat (agent.chat): the first turn forks
// the run's snapshot session, later turns load the chat's own session.
// Nothing is committed; the agent may send feedback to the workflow.
type Chat struct {
	runner    core.AgentRunner
	sandboxes core.SandboxDriver
	tools     ChatTools
	snaps     ChatSnapshots
	feedback  FeedbackSender
}

// NewChat returns the agent.chat handler; the agent runs in a sandbox of
// sandboxes, one per turn.
func NewChat(runner core.AgentRunner, sandboxes core.SandboxDriver, tools ChatTools, snaps ChatSnapshots, feedback FeedbackSender) *Chat {
	return &Chat{runner: runner, sandboxes: sandboxes, tools: tools, snaps: snaps, feedback: feedback}
}

// ChatParams are the parameters of an agent.chat job.
type ChatParams struct {
	ChatID     string         `json:"chat_id"`
	InstanceID string         `json:"instance_id"`
	Runner     string         `json:"runner"`
	ForkFrom   string         `json:"fork_from,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	Text       string         `json:"text"`
	Repos      []core.RepoRef `json:"repos"`
}

// Handle runs the turn; the output carries the chat's session_id and the
// agent's reply.
func (c *Chat) Handle(ctx context.Context, job core.Job, _ core.WorkspaceDir, sink core.ProgressSink) (core.JobResult, error) {
	p, err := params[ChatParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	_ = sink.Emit(ctx, "user_message", map[string]any{"text": p.Text})
	failed := func(err error) (core.JobResult, error) {
		return core.JobResult{Status: core.JobFailed, Port: "failed", Error: err.Error()}, nil
	}
	ws, notes, err := c.snaps.ChatSnapshot(ctx, p.InstanceID, p.ChatID, core.WorkspaceRef{Repos: p.Repos})
	if err != nil {
		return failed(fmt.Errorf("chat snapshot: %w", err))
	}
	sb, lis, addr, err := jobSandbox(ctx, c.sandboxes, job.ID)
	if err != nil {
		return failed(err)
	}
	defer destroySandbox(ctx, sb)
	mcp, err := c.tools.ExpectChat(ctx, job.ID, func(ctx context.Context, text string) (string, error) {
		return c.feedback.SendFeedback(ctx, job.ID, text)
	}, lis, addr)
	if err != nil {
		return core.JobResult{}, fmt.Errorf("chat tools: %w", err)
	}
	defer c.tools.Forget(job.ID)
	spec := core.AgentSpec{Runner: p.Runner, Sandbox: sb, Cwd: ws.Path, MCP: []core.MCPServer{mcp}}
	prompt := p.Text
	if p.SessionID != "" {
		spec.SessionID = p.SessionID
	} else {
		spec.ForkFrom = p.ForkFrom
		prompt = chatPreamble(ws, notes) + "\n\n" + p.Text
	}
	if p.SessionID != "" && len(notes) > 0 {
		prompt = "(" + strings.Join(notes, "; ") + ")\n\n" + p.Text
	}
	session, err := c.runner.Open(ctx, spec)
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
// feedback.
func chatPreamble(ws core.WorkspaceDir, notes []string) string {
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
	for _, n := range notes {
		b.WriteString("Note: " + n + ".\n")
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
