package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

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
	Server       core.WorkerServer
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
// node of a running workflow run, outside the workflow. Turns are worker jobs that are neither
// durable nor stored as workflow jobs: a turn whose worker is gone fails.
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

// ChatHistoryTurn is a replied turn in the params of a chat job.
type ChatHistoryTurn struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
	Reply  string `json:"reply"`
	At     string `json:"at"`
}

// newestTarget returns the newest node run of node that left a snapshot
// session; ErrNotFound when the node has no node run, ErrInvalidInput when
// none left a session.
func (s *ChatService) newestTarget(ctx context.Context, workflowRunID, node string) (core.NodeRun, error) {
	runs, err := s.d.NodeRuns.List(ctx, workflowRunID)
	if err != nil {
		return core.NodeRun{}, fmt.Errorf("node runs: %w", err)
	}
	var best *core.NodeRun
	found := false
	for i := range runs {
		if runs[i].NodeID != node {
			continue
		}
		found = true
		if snap, _ := runs[i].Output["chat_session_id"].(string); snap == "" {
			continue
		}
		if best == nil || runs[i].Number > best.Number {
			best = &runs[i]
		}
	}
	if !found {
		return core.NodeRun{}, fmt.Errorf("node %s of %s has no node run: %w", node, workflowRunID, core.ErrNotFound)
	}
	if best == nil {
		return core.NodeRun{}, fmt.Errorf("%s left no session to chat with (not an agent node, or the agent cannot fork sessions): %w",
			node, core.ErrInvalidInput)
	}
	return *best, nil
}

// stand puts c on node run run: its job, snapshot, worker and workspace. The
// chat's own session is cleared: the next turn forks from the snapshot.
func (s *ChatService) stand(ctx context.Context, c core.Chat, run core.NodeRun) (core.Chat, error) {
	snap, _ := run.Output["chat_session_id"].(string)
	jobID := run.JobID
	if jobID == "" {
		jobID = core.NodeRunID(run.WorkflowRunID, run.NodeID, run.Number)
	}
	job, err := s.d.Jobs.Get(ctx, jobID)
	if err != nil {
		return c, fmt.Errorf("job of %s#%d: %w", run.NodeID, run.Number, err)
	}
	var params struct {
		Agent string `json:"agent"`
	}
	if len(job.Params) > 0 {
		if err := json.Unmarshal(job.Params, &params); err != nil {
			return c, fmt.Errorf("job params: %w", err)
		}
	}
	worker := job.Worker
	if worker == "" && job.Result != nil {
		worker = job.Result.Worker
	}
	ws := core.WorkspaceRef{}
	for _, r := range job.Workspace.Repos {
		r.ReadOnly, r.From = true, ""
		ws.Repos = append(ws.Repos, r)
	}
	c.Number, c.SourceJobID, c.SnapshotSessionID, c.Worker, c.Agent, c.Workspace, c.SessionID =
		run.Number, jobID, snap, worker, params.Agent, ws, ""
	return c, nil
}

// Send sends the user's text to the chat of node of a running workflow run:
// it creates the chat with its first message and moves it to the node's
// newest node run that left a snapshot session when it stands on an older
// one. The turn is an agent.chat job to the chat's worker. It fails when the
// chat is answering or its worker is not connected (a new chat is then not
// stored). It returns the chat and the job ID.
func (s *ChatService) Send(ctx context.Context, workflowRunID, node, text, user string) (core.Chat, string, error) {
	if strings.TrimSpace(text) == "" {
		return core.Chat{}, "", fmt.Errorf("the message is empty: %w", core.ErrInvalidInput)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.running(ctx, workflowRunID); err != nil {
		return core.Chat{}, "", err
	}
	target, err := s.newestTarget(ctx, workflowRunID, node)
	if err != nil {
		return core.Chat{}, "", err
	}
	all, err := s.d.Chats.List(ctx, workflowRunID)
	if err != nil {
		return core.Chat{}, "", fmt.Errorf("list chats: %w", err)
	}
	c, exists := core.NodeChat(all, node)
	if exists && c.Running() {
		return core.Chat{}, "", ErrChatBusy
	}
	if !exists {
		now := s.d.Clock.Now()
		c = core.Chat{WorkflowRunID: workflowRunID, Node: node, CreatedBy: user, CreatedAt: now, UpdatedAt: now}
	}
	if !exists || c.Number < target.Number {
		if c, err = s.stand(ctx, c, target); err != nil {
			return core.Chat{}, "", err
		}
	}
	if !s.d.Registry.IsConnected(c.Worker) {
		return core.Chat{}, "", fmt.Errorf("worker %s of the chat is offline: %w", c.Worker, core.ErrNotConnected)
	}
	if c.ID == "" {
		c.ID = s.d.IDs.NewID()
	}
	var history []ChatHistoryTurn
	if c.SessionID == "" {
		for _, t := range c.Turns {
			if t.Status == core.JobOK && t.Reply != "" {
				history = append(history, ChatHistoryTurn{Number: t.Number, Text: t.Text, Reply: t.Reply, At: t.At.UTC().Format(time.RFC3339)})
			}
		}
	}
	n := len(c.Turns) + 1
	jobID := core.ChatJobID(c.ID, n)
	p := map[string]any{"chat_id": c.ID, "workflow_run_id": c.WorkflowRunID, "agent": c.Agent, "number": c.Number,
		"fork_from": c.SnapshotSessionID, "session_id": c.SessionID, "text": text, "repos": c.Workspace.Repos}
	if len(history) > 0 {
		p["history"] = history
	}
	params, err := json.Marshal(p)
	if err != nil {
		return core.Chat{}, "", fmt.Errorf("chat params: %w", err)
	}
	now := s.d.Clock.Now()
	c.Turns = append(c.Turns, core.ChatTurn{JobID: jobID, Text: text, Number: c.Number, At: now})
	c.UpdatedAt = now
	if err := s.d.Chats.Put(ctx, c); err != nil {
		return core.Chat{}, "", fmt.Errorf("store chat: %w", err)
	}
	job := core.Job{ID: jobID, WorkflowRunID: c.WorkflowRunID, Kind: ChatJobKind, Worker: c.Worker, ConcurrencyPool: core.PoolHeavy, Params: params, CreatedAt: now}
	if err := s.d.Server.SendTo(ctx, c.Worker, core.CPMessage{Job: &job}); err != nil {
		if ferr := s.finishLocked(ctx, c, n, core.JobResult{Status: core.JobError, Error: "send to worker: " + err.Error()}); ferr != nil {
			return core.Chat{}, "", ferr
		}
		return core.Chat{}, "", fmt.Errorf("send to worker %s: %w", c.Worker, err)
	}
	s.publish(c)
	return c, jobID, nil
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

// Result records the result of a chat turn (from the worker registry).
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

// FailRunning ends the running turns of chats on worker (every worker for
// ""): their results will never come, because the worker disconnected (a
// running job is abandoned) or the control plane restarted (turns are not
// durable).
func (s *ChatService) FailRunning(ctx context.Context, worker, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.d.Chats.List(ctx, "")
	if err != nil {
		return fmt.Errorf("list chats: %w", err)
	}
	for _, c := range list {
		if !c.Running() || (worker != "" && c.Worker != worker) {
			continue
		}
		if err := s.finishLocked(ctx, c, len(c.Turns), core.JobResult{Status: core.JobError, Error: reason}); err != nil {
			return err
		}
	}
	return nil
}

// WorkerDisconnected fails the running turns on the worker.
func (s *ChatService) WorkerDisconnected(ctx context.Context, worker string) {
	if err := s.FailRunning(ctx, worker, "the worker disconnected during the answer; send the message again"); err != nil {
		s.d.Logger.Warn("fail chat turns", "worker", worker, "error", err)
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

// List returns the visible chats of a workflow run ("" for all): those with
// a message, one per node, most recently updated first.
func (s *ChatService) List(ctx context.Context, workflowRunID string) ([]core.Chat, error) {
	all, err := s.d.Chats.List(ctx, workflowRunID)
	if err != nil {
		return nil, err
	}
	if workflowRunID != "" {
		return core.NodeChats(all), nil
	}
	var out []core.Chat
	byRun := map[string][]core.Chat{}
	var order []string
	for _, c := range all {
		if _, ok := byRun[c.WorkflowRunID]; !ok {
			order = append(order, c.WorkflowRunID)
		}
		byRun[c.WorkflowRunID] = append(byRun[c.WorkflowRunID], c)
	}
	for _, id := range order {
		out = append(out, core.NodeChats(byRun[id])...)
	}
	return out, nil
}

// Targets returns, per node, the newest node run of a workflow run that left
// a session a chat can start from (chat_session_id): where a message goes.
func (s *ChatService) Targets(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	runs, err := s.d.NodeRuns.List(ctx, workflowRunID)
	if err != nil {
		return nil, fmt.Errorf("node runs: %w", err)
	}
	var out []core.NodeRun
	idx := map[string]int{}
	for _, nr := range runs {
		if snap, _ := nr.Output["chat_session_id"].(string); snap == "" {
			continue
		}
		if i, ok := idx[nr.NodeID]; ok {
			if nr.Number > out[i].Number {
				out[i] = nr
			}
			continue
		}
		idx[nr.NodeID] = len(out)
		out = append(out, nr)
	}
	return out, nil
}

// WorkerConnected reports whether the chat's worker is connected.
func (s *ChatService) WorkerConnected(c core.Chat) bool { return s.d.Registry.IsConnected(c.Worker) }

func (s *ChatService) publish(c core.Chat) {
	msg := Message{Event: EventChat, Data: chatSummary(c)}
	s.d.Broadcaster.Publish(WorkflowRunTopic(c.WorkflowRunID), msg)
	s.d.Broadcaster.Publish(ChatsTopic, msg)
	s.d.Broadcaster.Publish(ChatTopic(c.ID), msg)
}

// ChatTopic is the topic of one chat's changes.
func ChatTopic(id string) string { return "chat:" + id }
