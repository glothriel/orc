package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"orc/internal/core"
)

// ChatJobKind is the job kind of a chat turn.
const ChatJobKind = "agent.chat"

// ErrChatBusy means the chat is still answering the previous message.
var ErrChatBusy = errors.New("the chat is still answering")

// FeedbackEvents publishes chat events into the event pipeline
// (events.Reconcile.Publish and events.EventRouter.Accepting).
type FeedbackEvents interface {
	// Accepting reports whether a waiting workflow run would receive ev now.
	Accepting(ctx context.Context, ev core.Event) (bool, error)
	// Publish adds ev to the inbox and routes it.
	Publish(ctx context.Context, ev core.Event) error
}

// ChatDeps are the dependencies of the chat service.
type ChatDeps struct {
	Chats        core.ChatStore
	WorkflowRuns WorkflowRunGetter
	NodeRuns     NodeRunLister
	Jobs         core.JobStore
	Registry     *Registry
	Server       core.EdgeServer
	Events       FeedbackEvents
	Broadcaster  Broadcaster
	Clock        core.Clock
	IDs          core.IDGen
	Logger       *slog.Logger
}

// WorkflowRunGetter reads a workflow run (core.WorkflowRunReader).
type WorkflowRunGetter interface {
	Get(ctx context.Context, id string) (core.WorkflowRun, error)
}

// ErrWorkflowRunEnded refuses a chat of a workflow run that is no longer
// running: chats live only as long as their run's workspace (and the
// agent's sessions) do.
var ErrWorkflowRunEnded = errors.New("the workflow run has ended; chats are only on running workflow runs")

// ChatService runs side chats: one-off conversations with the agent of a
// node run of a running workflow run, outside the workflow. Turns are edge jobs that are neither
// durable nor stored as workflow jobs: a turn whose edge is gone fails.
type ChatService struct {
	d  ChatDeps
	mu sync.Mutex
}

// NewChatService returns the chat service.
func NewChatService(d ChatDeps) *ChatService {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &ChatService{d: d}
}

// ChatsTopic is the topic of every chat change (the chat lists).
const ChatsTopic = "chats"

// Open starts a chat on the agent run node#number of a running workflow run.
// The run must have left a snapshot session (chat_session_id).
func (s *ChatService) Open(ctx context.Context, workflowRunID, node string, number int, user string) (core.Chat, error) {
	if err := s.running(ctx, workflowRunID); err != nil {
		return core.Chat{}, err
	}
	runs, err := s.d.NodeRuns.List(ctx, workflowRunID)
	if err != nil {
		return core.Chat{}, fmt.Errorf("node runs: %w", err)
	}
	var run *core.NodeRun
	for i := range runs {
		if runs[i].NodeID == node && runs[i].Number == number {
			run = &runs[i]
		}
	}
	if run == nil {
		return core.Chat{}, fmt.Errorf("node run %s#%d of %s: %w", node, number, workflowRunID, core.ErrNotFound)
	}
	snap, _ := run.Output["chat_session_id"].(string)
	if snap == "" {
		return core.Chat{}, fmt.Errorf("%s#%d left no session to chat with (not an agent run, or the agent cannot fork sessions): %w",
			node, number, core.ErrInvalidInput)
	}
	jobID := run.JobID
	if jobID == "" {
		jobID = core.NodeRunID(workflowRunID, node, number)
	}
	job, err := s.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return core.Chat{}, fmt.Errorf("job of %s#%d: %w", node, number, err)
	}
	var params struct {
		Agent string `json:"agent"`
	}
	if len(job.Params) > 0 {
		if err := json.Unmarshal(job.Params, &params); err != nil {
			return core.Chat{}, fmt.Errorf("job params: %w", err)
		}
	}
	edge := job.Edge
	if edge == "" && job.Result != nil {
		edge = job.Result.Edge
	}
	ws := core.WorkspaceRef{}
	for _, r := range job.Workspace.Repos {
		r.ReadOnly, r.From = true, ""
		ws.Repos = append(ws.Repos, r)
	}
	now := s.d.Clock.Now()
	c := core.Chat{ID: s.d.IDs.NewID(), WorkflowRunID: workflowRunID, Node: node, Number: number, SourceJobID: jobID,
		SnapshotSessionID: snap, Edge: edge, Agent: params.Agent, Workspace: ws, CreatedBy: user, CreatedAt: now, UpdatedAt: now}
	if err := s.d.Chats.Put(ctx, c); err != nil {
		return core.Chat{}, fmt.Errorf("store chat: %w", err)
	}
	s.publish(c)
	return c, nil
}

// Send starts a turn: the user's text goes to the chat's edge as an
// agent.chat job. It fails when the chat is answering or its edge is not
// connected.
func (s *ChatService) Send(ctx context.Context, chatID, text string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.d.Chats.Get(ctx, chatID)
	if err != nil {
		return "", err
	}
	if c.Running() {
		return "", ErrChatBusy
	}
	if err := s.running(ctx, c.WorkflowRunID); err != nil {
		return "", err
	}
	if !s.d.Registry.IsConnected(c.Edge) {
		return "", fmt.Errorf("edge %s of the chat is offline: %w", c.Edge, core.ErrNotConnected)
	}
	n := len(c.Turns) + 1
	jobID := core.ChatJobID(c.ID, n)
	params, err := json.Marshal(map[string]any{"chat_id": c.ID, "workflow_run_id": c.WorkflowRunID, "agent": c.Agent,
		"fork_from": c.SnapshotSessionID, "session_id": c.SessionID, "text": text, "repos": c.Workspace.Repos})
	if err != nil {
		return "", fmt.Errorf("chat params: %w", err)
	}
	now := s.d.Clock.Now()
	c.Turns = append(c.Turns, core.ChatTurn{JobID: jobID, Text: text, At: now})
	c.UpdatedAt = now
	if err := s.d.Chats.Put(ctx, c); err != nil {
		return "", fmt.Errorf("store chat: %w", err)
	}
	job := core.Job{ID: jobID, WorkflowRunID: c.WorkflowRunID, Kind: ChatJobKind, Edge: c.Edge, Params: params, CreatedAt: now}
	if err := s.d.Server.SendTo(ctx, c.Edge, core.CPMessage{Job: &job}); err != nil {
		if ferr := s.finishLocked(ctx, c, n, core.JobResult{Status: core.JobError, Error: "send to edge: " + err.Error()}); ferr != nil {
			return "", ferr
		}
		return "", fmt.Errorf("send to edge %s: %w", c.Edge, err)
	}
	s.publish(c)
	return jobID, nil
}

// running fails unless the workflow run is running.
func (s *ChatService) running(ctx context.Context, workflowRunID string) error {
	inst, err := s.d.WorkflowRuns.Get(ctx, workflowRunID)
	if err != nil {
		return fmt.Errorf("workflow run %s: %w", workflowRunID, err)
	}
	if inst.Status != core.WorkflowRunRunning {
		return fmt.Errorf("%s (%s): %w: %w", workflowRunID, inst.Status, ErrWorkflowRunEnded, core.ErrInvalidInput)
	}
	return nil
}

// Result records the result of a chat turn (from the edge registry).
func (s *ChatService) Result(ctx context.Context, jobID string, res core.JobResult) error {
	chatID, n, ok := core.ChatOfJob(jobID)
	if !ok {
		return fmt.Errorf("not a chat job: %s", jobID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.d.Chats.Get(ctx, chatID)
	if err != nil {
		return err
	}
	return s.finishLocked(ctx, c, n, res)
}

func (s *ChatService) finishLocked(ctx context.Context, c core.Chat, n int, res core.JobResult) error {
	if n < 1 || n > len(c.Turns) || c.Turns[n-1].Status != "" {
		s.d.Logger.Debug("chat result of an unknown or finished turn dropped", "chat", c.ID, "turn", n)
		return nil
	}
	t := &c.Turns[n-1]
	t.Status, t.Error, t.FinishedAt = res.Status, res.Error, s.d.Clock.Now()
	t.Reply, _ = res.Output["reply"].(string)
	if sid, _ := res.Output["session_id"].(string); sid != "" {
		c.SessionID = sid
	}
	c.UpdatedAt = t.FinishedAt
	if err := s.d.Chats.Put(ctx, c); err != nil {
		return fmt.Errorf("store chat: %w", err)
	}
	s.publish(c)
	return nil
}

// FailRunning ends the running turns of chats on edge (every edge for
// ""): their results will never come, because the edge disconnected (a
// running job is abandoned) or the control plane restarted (turns are not
// durable).
func (s *ChatService) FailRunning(ctx context.Context, edge, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.d.Chats.List(ctx, "")
	if err != nil {
		return fmt.Errorf("list chats: %w", err)
	}
	for _, c := range list {
		if !c.Running() || (edge != "" && c.Edge != edge) {
			continue
		}
		if err := s.finishLocked(ctx, c, len(c.Turns), core.JobResult{Status: core.JobError, Error: reason}); err != nil {
			return err
		}
	}
	return nil
}

// EdgeDisconnected fails the running turns on the edge.
func (s *ChatService) EdgeDisconnected(ctx context.Context, edge string) {
	if err := s.FailRunning(ctx, edge, "the edge disconnected during the answer; send the message again"); err != nil {
		s.d.Logger.Warn("fail chat turns", "edge", edge, "error", err)
	}
}

// Feedback sends the text of a running chat turn to the chat's workflow
// as a chat.feedback event (from the human who opened the chat). It is
// refused when no step of the workflow run waits for chat feedback.
func (s *ChatService) Feedback(ctx context.Context, fb core.Feedback) core.FeedbackReply {
	reply := core.FeedbackReply{RequestID: fb.RequestID}
	chatID, n, ok := core.ChatOfJob(fb.JobID)
	if !ok {
		reply.Error = "not a chat job"
		return reply
	}
	c, err := s.d.Chats.Get(ctx, chatID)
	if err != nil {
		reply.Error = "unknown chat: " + err.Error()
		return reply
	}
	if n != len(c.Turns) || !c.Running() {
		reply.Error = "the chat turn is over"
		return reply
	}
	ev := s.feedbackEvent(c, fb.Text, n)
	accepting, err := s.d.Events.Accepting(ctx, ev)
	if err != nil {
		reply.Error = "check the workflow: " + err.Error()
		return reply
	}
	if !accepting {
		reply.Error = "the workflow does not accept feedback right now: no step of it waits for chat feedback. Tell the user; nothing was sent."
		return reply
	}
	if err := s.d.Events.Publish(ctx, ev); err != nil {
		reply.Error = "send to the workflow: " + err.Error()
		return reply
	}
	s.d.Logger.Info("chat feedback sent", "chat", c.ID, "workflow_run", c.WorkflowRunID)
	reply.Message = "Sent to the workflow; it will act on it."
	return reply
}

// AcceptsFeedback reports whether the workflow of a chat waits for chat
// feedback now.
func (s *ChatService) AcceptsFeedback(ctx context.Context, c core.Chat) (bool, error) {
	return s.d.Events.Accepting(ctx, s.feedbackEvent(c, "", len(c.Turns)))
}

func (s *ChatService) feedbackEvent(c core.Chat, text string, turn int) core.Event {
	return core.Event{Type: core.ChatFeedbackEvent, Subject: "chat:" + c.ID, Actor: core.Actor{Login: c.CreatedBy},
		Data:        map[string]any{"chat_id": c.ID, "node": c.Node, "number": c.Number, "text": text},
		WorkflowRun: c.WorkflowRunID,
		DedupeKey:   fmt.Sprintf("chat:%s:%d", c.ID, turn), At: s.d.Clock.Now()}
}

// Get returns a chat.
func (s *ChatService) Get(ctx context.Context, id string) (core.Chat, error) {
	return s.d.Chats.Get(ctx, id)
}

// List returns the chats of a workflow run ("" for all), newest first.
func (s *ChatService) List(ctx context.Context, workflowRunID string) ([]core.Chat, error) {
	return s.d.Chats.List(ctx, workflowRunID)
}

// Targets returns the node runs of a workflow run that left a session a chat
// can start from (chat_session_id).
func (s *ChatService) Targets(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	runs, err := s.d.NodeRuns.List(ctx, workflowRunID)
	if err != nil {
		return nil, fmt.Errorf("node runs: %w", err)
	}
	var out []core.NodeRun
	for _, nr := range runs {
		if snap, _ := nr.Output["chat_session_id"].(string); snap != "" {
			out = append(out, nr)
		}
	}
	return out, nil
}

// EdgeConnected reports whether the chat's edge is connected.
func (s *ChatService) EdgeConnected(c core.Chat) bool { return s.d.Registry.IsConnected(c.Edge) }

func (s *ChatService) publish(c core.Chat) {
	msg := Message{Event: EventChat, Data: chatSummary(c)}
	s.d.Broadcaster.Publish(WorkflowRunTopic(c.WorkflowRunID), msg)
	s.d.Broadcaster.Publish(ChatsTopic, msg)
	s.d.Broadcaster.Publish(ChatTopic(c.ID), msg)
}

// ChatTopic is the topic of one chat's changes.
func ChatTopic(id string) string { return "chat:" + id }
