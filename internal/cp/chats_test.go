package cp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/store/memory"
	sysmemory "orc/internal/sys/memory"
	"orc/internal/transport/inproc"
)

// fakeFeedback records published chat events; accepting says whether a
// wait would take them.
type fakeFeedback struct {
	mu        sync.Mutex
	accepting bool
	err       error
	published []core.Event
}

func (f *fakeFeedback) Accepting(context.Context, core.Event) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accepting, f.err
}

func (f *fakeFeedback) Publish(_ context.Context, ev core.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, ev)
	return nil
}

type chatFixture struct {
	ctx      context.Context //nolint:containedctx // test lifetime
	hub      *cp.Hub
	workers  *inproc.Hub
	registry *cp.Registry
	chats    *cp.ChatService
	store    *memory.Chats
	runs     *memory.NodeRuns
	jobs     *memory.Jobs
	insts    *memory.WorkflowRuns
	fb       *fakeFeedback
	api      *cp.API
}

type seqIDs struct{ n int }

func (s *seqIDs) NewID() string { s.n++; return "c" + string(rune('0'+s.n)) }

func newChatFixture(t *testing.T) *chatFixture {
	t.Helper()
	clock := sysmemory.NewClock(t0)
	f := &chatFixture{ctx: context.Background(), hub: cp.NewHub(), workers: inproc.NewHub(), runs: memory.NewNodeRuns(), jobs: memory.NewJobs(), insts: memory.NewWorkflowRuns(), fb: &fakeFeedback{}}
	f.registry = cp.NewRegistry(cp.RegistryDeps{Jobs: f.jobs, Events: memory.NewJobEvents(), Server: f.workers, Clock: clock})
	f.store = memory.NewChats()
	f.chats = cp.NewChatService(cp.ChatDeps{Chats: f.store, WorkflowRuns: f.insts, NodeRuns: f.runs, Jobs: f.jobs, Registry: f.registry,
		Server: f.workers, Events: f.fb, Broadcaster: f.hub, Clock: clock, IDs: &seqIDs{}})
	f.registry.SetChats(f.chats)
	f.api = cp.NewAPI(cp.APIDeps{WorkflowRuns: f.insts, Broadcaster: f.hub, Chats: f.chats, Clock: clock},
		cp.APIConfig{Username: "admin", Password: "pw"})
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { _ = f.workers.Serve(ctx, f.registry); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	require.NoError(t, f.insts.Create(f.ctx, core.WorkflowRun{ID: "i", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "plan", Number: 1, Status: core.NodeRunDone, JobID: "i/plan/1",
		Output: map[string]any{"session_id": "s1", "chat_session_id": "snap1"}}))
	require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "wait", Number: 1, Status: core.NodeRunRunning}))
	require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "lost", Number: 1, Status: core.NodeRunDone,
		Output: map[string]any{"chat_session_id": "snap2"}}))
	require.NoError(t, f.jobs.Put(f.ctx, core.Job{ID: "i/plan/1", WorkflowRunID: "i", Kind: "agent", Worker: "laptop", Params: json.RawMessage(`{"agent":"claude"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/1", From: "main", Manifest: "base: main\n"}, {Repo: "org/web", ReadOnly: true}}}}))
	_, err := f.jobs.SetResult(f.ctx, "i/plan/1", core.JobResult{Status: core.JobOK, Worker: "laptop"})
	require.NoError(t, err)
	return f
}

func (f *chatFixture) do(t *testing.T, method, path, body string, out any) int {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.SetBasicAuth("admin", "pw")
	rr := httptest.NewRecorder()
	f.api.ServeHTTP(rr, req)
	if out != nil && rr.Code < 300 {
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), out), rr.Body.String())
	}
	return rr.Code
}

func (f *chatFixture) worker(t *testing.T) *inproc.Client {
	t.Helper()
	c := f.workers.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: "laptop", Repos: []string{"org/*"}}))
	require.Eventually(t, func() bool { return f.registry.IsConnected("laptop") }, 5*time.Second, 10*time.Millisecond)
	return c
}

func recvCP(t *testing.T, c *inproc.Client) core.CPMessage {
	t.Helper()
	msg, err := c.Recv(context.Background())
	require.NoError(t, err)
	return msg
}

func (f *chatFixture) send(t *testing.T, node, text string, out *cp.SendChatResponse) int {
	t.Helper()
	body, err := json.Marshal(map[string]string{"node": node, "text": text})
	require.NoError(t, err)
	return f.do(t, http.MethodPost, "/api/workflow-runs/i/chats", string(body), out)
}

func jobParams(t *testing.T, job *core.Job) map[string]any {
	t.Helper()
	require.NotNil(t, job)
	var p map[string]any
	require.NoError(t, json.Unmarshal(job.Params, &p))
	return p
}

func TestChatAPI(t *testing.T) {
	f := newChatFixture(t)
	all, cancel := f.hub.Subscribe(cp.ChatsTopic)
	defer cancel()

	for _, tc := range []struct {
		node, text string
		code       int
	}{
		{"", "hi", http.StatusBadRequest},
		{"plan", " ", http.StatusBadRequest},
		{"nope", "hi", http.StatusNotFound},
		{"wait", "hi", http.StatusBadRequest},
	} {
		require.Equal(t, tc.code, f.send(t, tc.node, tc.text, nil), tc.node+tc.text)
	}
	require.Equal(t, http.StatusConflict, f.send(t, "plan", "hi", nil), "the worker is offline")
	var list []cp.ChatView
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats", "", &list))
	require.Empty(t, list, "an offline worker leaves no chat")
	require.Equal(t, http.StatusNotFound, f.do(t, http.MethodGet, "/api/chats/nope", "", nil))
	require.Equal(t, http.StatusNotFound, f.do(t, http.MethodGet, "/api/chats", "", nil))

	e := f.worker(t)
	var sent cp.SendChatResponse
	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "Why?", &sent))
	require.Equal(t, cp.SendChatResponse{ChatID: "c1", JobID: "chat/c1/1"}, sent)
	require.Equal(t, cp.EventChat, (<-all).Event)
	job := recvCP(t, e).Job
	require.Equal(t, cp.ChatJobKind, job.Kind)
	require.Equal(t, core.PoolHeavy, job.ConcurrencyPool)
	require.Empty(t, job.Workspace.Repos, "the worker takes no workflow run locks for a chat")
	p := jobParams(t, job)
	require.Equal(t, "snap1", p["fork_from"])
	require.Empty(t, p["session_id"])
	require.Equal(t, "Why?", p["text"])
	require.Equal(t, "c1", p["chat_id"])
	require.EqualValues(t, 1, p["number"])
	require.NotContains(t, p, "history")
	stored, err := f.chats.Get(f.ctx, "c1")
	require.NoError(t, err)
	require.Equal(t, "claude", stored.Agent)
	require.Equal(t, "admin", stored.CreatedBy)
	require.Equal(t, []core.RepoRef{{Repo: "org/api", Branch: "bot/1", ReadOnly: true, Manifest: "base: main\n"}, {Repo: "org/web", ReadOnly: true}}, stored.Workspace.Repos,
		"every repository read-only, no from")
	require.Equal(t, http.StatusConflict, f.send(t, "plan", "again", nil), "still answering")

	// feedback: refused while nothing waits, sent when a wait accepts
	feedback := func(jobID string) core.FeedbackReply {
		require.NoError(t, e.Send(f.ctx, core.WorkerMessage{Feedback: &core.Feedback{RequestID: "r", JobID: jobID, Text: "use X"}}))
		for {
			if m := recvCP(t, e); m.FeedbackReply != nil {
				return *m.FeedbackReply
			}
		}
	}
	require.Contains(t, feedback("chat/c1/1").Error, "does not accept feedback")
	f.fb.accepting = true
	r := feedback("chat/c1/1")
	require.Empty(t, r.Error)
	require.Contains(t, r.Message, "Sent to the workflow")
	require.Len(t, f.fb.published, 1)
	ev := f.fb.published[0]
	require.Equal(t, core.ChatFeedbackEvent, ev.Type)
	require.Equal(t, "admin", ev.Actor.Login)
	require.Equal(t, "chat:c1:1", ev.DedupeKey)
	require.Equal(t, "i", ev.WorkflowRun, "directed to the chat's workflow run")
	require.Equal(t, map[string]any{"chat_id": "c1", "node": "plan", "number": 1, "text": "use X"}, ev.Data)
	require.Contains(t, feedback("i/plan/1").Error, "not a chat job")
	require.Contains(t, feedback("chat/zz/1").Error, "unknown chat")
	require.Contains(t, feedback("chat/c1/7").Error, "turn is over")
	f.fb.err = errors.New("db down")
	require.Contains(t, feedback("chat/c1/1").Error, "db down")
	f.fb.err = nil

	// the result finishes the turn; the next one loads the chat's session
	require.NoError(t, e.Send(f.ctx, core.WorkerMessage{Result: &core.JobMessageResult{JobID: "chat/c1/1",
		Result: core.JobResult{Status: core.JobOK, Output: map[string]any{"session_id": "chat-s", "reply": "Because."}}}}))
	require.Eventually(t, func() bool {
		c, err := f.chats.Get(f.ctx, "c1")
		require.NoError(t, err)
		return !c.Running()
	}, 5*time.Second, 10*time.Millisecond)
	var d cp.ChatDetail
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/chats/c1", "", &d))
	require.True(t, d.WorkerConnected)
	require.True(t, d.AcceptsFeedback)
	require.Zero(t, d.MovesTo)
	require.Len(t, d.Items, 1)
	require.Equal(t, "ok", d.Items[0].Status)
	require.Equal(t, 1, d.Items[0].Number)
	require.Equal(t, "Because.", d.Items[0].Reply)
	require.Equal(t, "Why?", d.Title)
	require.Contains(t, feedback("chat/c1/1").Error, "turn is over")

	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "And?", &sent))
	require.Equal(t, "c1", sent.ChatID, "the node's chat is reused")
	p = jobParams(t, recvCP(t, e).Job)
	require.Equal(t, "chat-s", p["session_id"])
	require.NotContains(t, p, "history", "a turn with a session carries none")
	// a late or duplicate result of an earlier turn is dropped
	require.NoError(t, f.chats.Result(f.ctx, "chat/c1/1", core.JobResult{Status: core.JobFailed}))
	require.NoError(t, f.chats.Result(f.ctx, "chat/c1/2", core.JobResult{Status: core.JobError, Error: "agent died"}))
	require.Error(t, f.chats.Result(f.ctx, "i/plan/1", core.JobResult{}))
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/chats/c1", "", &d))
	require.Equal(t, "failed", d.Status)
	require.Equal(t, "ok", d.Items[0].Status, "the first turn kept its result")

	// a turn running when its worker disconnects fails; the chat takes new messages
	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "Third?", &sent))
	recvCP(t, e)
	require.NoError(t, e.Close())
	require.Eventually(t, func() bool {
		c, err := f.chats.Get(f.ctx, "c1")
		require.NoError(t, err)
		return !c.Running() && c.Turns[2].Status == core.JobError
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, f.chats.FailRunning(f.ctx, "", "restart"), "nothing left running")

	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats", "", &list))
	require.Len(t, list, 1)
	require.Equal(t, 3, list[0].Turns)
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/other/chats", "", &list))
	require.Empty(t, list)
}

// TestChatMovesToNewestNodeRun: a message after a newer node run moves the
// chat and carries the earlier turns; they are also carried after a failed move.
func TestChatMovesToNewestNodeRun(t *testing.T) {
	f := newChatFixture(t)
	e := f.worker(t)
	var sent cp.SendChatResponse
	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "Why?", &sent))
	recvCP(t, e)
	require.NoError(t, e.Send(f.ctx, core.WorkerMessage{Result: &core.JobMessageResult{JobID: "chat/c1/1",
		Result: core.JobResult{Status: core.JobOK, Output: map[string]any{"session_id": "chat-s", "reply": "Because."}}}}))
	require.Eventually(t, func() bool {
		c, _ := f.chats.Get(f.ctx, "c1")
		return !c.Running()
	}, 5*time.Second, 10*time.Millisecond)

	// plan runs again, on another worker job
	require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: "i", NodeID: "plan", Number: 2, Status: core.NodeRunDone, JobID: "i/plan/2",
		Output: map[string]any{"chat_session_id": "snap3"}}))
	require.NoError(t, f.jobs.Put(f.ctx, core.Job{ID: "i/plan/2", WorkflowRunID: "i", Kind: "agent", Worker: "laptop", Params: json.RawMessage(`{"agent":"claude"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/2", From: "main"}}}}))
	var d cp.ChatDetail
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/chats/c1", "", &d))
	require.Equal(t, 2, d.MovesTo)
	var targets []cp.ChatTargetView
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chat-targets", "", &targets))
	require.Len(t, targets, 2, "plan and lost; plan once")
	for _, tg := range targets {
		if tg.Node == "plan" {
			require.Equal(t, 2, tg.Number)
		}
	}

	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "Now?", &sent))
	require.Equal(t, "c1", sent.ChatID)
	p := jobParams(t, recvCP(t, e).Job)
	require.Equal(t, "snap3", p["fork_from"])
	require.Empty(t, p["session_id"])
	require.EqualValues(t, 2, p["number"])
	require.Equal(t, []any{map[string]any{"number": float64(1), "text": "Why?", "reply": "Because.", "at": t0.UTC().Format(time.RFC3339)}}, p["history"])
	c, err := f.chats.Get(f.ctx, "c1")
	require.NoError(t, err)
	require.Equal(t, 2, c.Number)
	require.Equal(t, "i/plan/2", c.SourceJobID)
	require.Equal(t, "snap3", c.SnapshotSessionID)
	require.Equal(t, "bot/2", c.Workspace.Repos[0].Branch)
	require.Empty(t, c.SessionID)
	require.Equal(t, 2, c.Turns[1].Number)
	require.Equal(t, 1, c.Turns[0].Number)

	// the moved turn fails: the next one still carries the history
	require.NoError(t, f.chats.Result(f.ctx, "chat/c1/2", core.JobResult{Status: core.JobError, Error: "boom"}))
	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "Again?", &sent))
	p = jobParams(t, recvCP(t, e).Job)
	require.Len(t, p["history"], 1, "only replied turns")
	require.EqualValues(t, 2, p["number"])
}

// TestChatsOnePerNode: stored empty and older duplicate chats are hidden.
func TestChatsOnePerNode(t *testing.T) {
	f := newChatFixture(t)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	turn := []core.ChatTurn{{JobID: "chat/x/1", Text: "hi", Status: core.JobOK, At: at(0)}}
	for _, c := range []core.Chat{
		{ID: "old", WorkflowRunID: "i", Node: "plan", Turns: turn, UpdatedAt: at(1)},
		{ID: "new", WorkflowRunID: "i", Node: "plan", Turns: turn, UpdatedAt: at(2)},
		{ID: "empty", WorkflowRunID: "i", Node: "plan", UpdatedAt: at(3)},
		{ID: "emptyother", WorkflowRunID: "i", Node: "lost", UpdatedAt: at(4)},
	} {
		require.NoError(t, f.store.Put(f.ctx, c))
	}
	var list []cp.ChatView
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats", "", &list))
	require.Len(t, list, 1)
	require.Equal(t, "new", list[0].ID)
}

// TestRegistryWithoutChats: a chat result is dropped and feedback is
// answered with an error when no chat service is set.
// TestChatOnEndedWorkflowRun: chats are only on running workflow runs; an
// ended one's chat stays readable.
func TestChatOnEndedWorkflowRun(t *testing.T) {
	f := newChatFixture(t)
	f.worker(t)
	var sent cp.SendChatResponse
	require.Equal(t, http.StatusAccepted, f.send(t, "plan", "hi", &sent))
	require.NoError(t, f.insts.Finish(f.ctx, "i", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	require.Equal(t, http.StatusBadRequest, f.send(t, "plan", "again", nil))
	var d cp.ChatDetail
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/chats/"+sent.ChatID, "", &d), "an ended workflow run's chats stay readable")
	require.False(t, d.WorkflowRunRunning)
	require.Zero(t, d.MovesTo)
	_, _, err := f.chats.Send(f.ctx, "i", "plan", "hi", "admin")
	require.ErrorIs(t, err, cp.ErrWorkflowRunEnded)
	_, _, err = f.chats.Send(f.ctx, "nope", "plan", "hi", "admin")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestRegistryWithoutChats(t *testing.T) {
	workers := inproc.NewHub()
	reg := cp.NewRegistry(cp.RegistryDeps{Jobs: memory.NewJobs(), Events: memory.NewJobEvents(), Server: workers, Clock: sysmemory.NewClock(t0)})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = workers.Serve(ctx, reg); close(done) }()
	defer func() { cancel(); <-done }()
	e := workers.Client()
	require.NoError(t, e.Connect(ctx, core.WorkerInfo{ID: "laptop"}))
	require.NoError(t, e.Send(ctx, core.WorkerMessage{Result: &core.JobMessageResult{JobID: "chat/c/1", Result: core.JobResult{Status: core.JobOK}}}))
	require.NoError(t, e.Send(ctx, core.WorkerMessage{Feedback: &core.Feedback{RequestID: "r", JobID: "chat/c/1"}}))
	m := recvCP(t, e)
	require.NotNil(t, m.FeedbackReply)
	require.Contains(t, m.FeedbackReply.Error, "no chats")
}

// TestChatStreams: the chats topic and a chat's topic stream changes.
func TestChatStreams(t *testing.T) {
	f := newChatFixture(t)
	srv := httptest.NewServer(f.api)
	defer srv.Close()
	for _, path := range []string{"chats", "chat:c1"} {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/stream?topic="+path, nil)
		require.NoError(t, err)
		req.SetBasicAuth("admin", "pw")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
		go func() {
			time.Sleep(50 * time.Millisecond)
			f.hub.Publish(cp.ChatsTopic, cp.Message{Event: cp.EventChat, Data: map[string]any{"id": "c1"}})
			f.hub.Publish(cp.ChatTopic("c1"), cp.Message{Event: cp.EventChat, Data: map[string]any{"id": "c1"}})
		}()
		buf := make([]byte, 256)
		n, err := io.ReadAtLeast(resp.Body, buf, len(": open\n\n"))
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(string(buf[:n]), ": open\n\n"), "the open comment comes first")
		for !strings.Contains(string(buf[:n]), `"event":"chat"`) {
			m, err := resp.Body.Read(buf[n:])
			require.NoError(t, err)
			n += m
		}
		cancel()
		_ = resp.Body.Close()
	}
}

// Reading a chat is served from the store: it needs no worker, so it starts
// no sandbox on a sleeping one.
func TestChatReadNeedsNoWorker(t *testing.T) {
	f := newChatFixture(t)
	require.NoError(t, f.store.Put(f.ctx, core.Chat{ID: "c1", WorkflowRunID: "i", Node: "plan", Number: 1, CreatedAt: t0, UpdatedAt: t0,
		Turns: []core.ChatTurn{{JobID: "chat/c1/1", Text: "hi", Status: core.JobOK, At: t0}}}))
	require.False(t, f.registry.IsConnected("laptop"))
	var got cp.ChatDetail
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/chats/c1", "", &got))
	require.Equal(t, "c1", got.ID)
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats", "", nil))
}

// TestRegistryOrphanSandboxes: the CP answers a registration with the kept
// sandboxes whose workflow run is not running; a running one stays.
func TestRegistryOrphanSandboxes(t *testing.T) {
	workers := inproc.NewHub()
	runs := memory.NewWorkflowRuns()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	reg := cp.NewRegistry(cp.RegistryDeps{Jobs: memory.NewJobs(), WorkflowRuns: runs, Events: memory.NewJobEvents(), Server: workers, Clock: sysmemory.NewClock(t0)})
	go func() { _ = workers.Serve(ctx, reg); close(done) }()
	defer func() { cancel(); <-done }()
	require.NoError(t, runs.Create(ctx, core.WorkflowRun{ID: "live", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, runs.Create(ctx, core.WorkflowRun{ID: "over", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, runs.Finish(ctx, "over", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))

	// a child on the sandbox of its finished parent keeps that sandbox
	require.NoError(t, runs.Create(ctx, core.WorkflowRun{ID: "child", SandboxRunID: "shared", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0}))

	e := workers.Client()
	require.NoError(t, e.Connect(ctx, core.WorkerInfo{ID: "laptop", Sandboxes: []string{
		core.WorkflowRunSandboxID("live"), core.WorkflowRunSandboxID("over"), core.WorkflowRunSandboxID("unknown"),
		core.WorkflowRunSandboxID("shared"), core.WorkflowRunSandboxID("child")}}))
	m := recvCP(t, e)
	require.Equal(t, []string{core.WorkflowRunSandboxID("over"), core.WorkflowRunSandboxID("unknown"), core.WorkflowRunSandboxID("child")}, m.DestroySandboxes)

	// no kept sandboxes: nothing is sent
	e2 := workers.Client()
	require.NoError(t, e2.Connect(ctx, core.WorkerInfo{ID: "desk"}))
	require.NoError(t, workers.SendTo(ctx, "desk", core.CPMessage{Cancel: "x"}))
	require.Equal(t, "x", recvCP(t, e2).Cancel)
}

func TestChatTreeAndTargets(t *testing.T) {
	f := newChatFixture(t)
	require.NoError(t, f.insts.Create(f.ctx, core.WorkflowRun{ID: "k", WorkflowName: "d", ParentID: "i", Subject: "org/api#1", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, f.insts.Create(f.ctx, core.WorkflowRun{ID: "done", WorkflowName: "d", ParentID: "k", Status: core.WorkflowRunSuccess, CreatedAt: t0}))
	for _, id := range []string{"k", "done"} {
		require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: id, NodeID: "dev", Number: 2, Status: core.NodeRunDone,
			Output: map[string]any{"chat_session_id": "x"}}))
	}
	oneTurn := []core.ChatTurn{{JobID: "chat/x/1", Text: "hi", At: t0}}
	require.NoError(t, f.runs.Upsert(f.ctx, core.NodeRun{WorkflowRunID: "k", NodeID: "plain", Number: 1, Status: core.NodeRunDone}))
	require.NoError(t, f.store.Put(f.ctx, core.Chat{ID: "ck", WorkflowRunID: "k", Node: "dev", Number: 2, CreatedAt: t0, UpdatedAt: t0, Turns: oneTurn}))
	require.NoError(t, f.store.Put(f.ctx, core.Chat{ID: "ci", WorkflowRunID: "i", Node: "plan", Number: 1, CreatedAt: t0, UpdatedAt: t0.Add(time.Second), Turns: oneTurn}))

	var list []cp.ChatView
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats", "", &list))
	require.Len(t, list, 1)
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chats?tree=1", "", &list))
	require.Len(t, list, 2)
	require.Equal(t, "ci", list[0].ID)
	require.Equal(t, http.StatusNotFound, f.do(t, http.MethodGet, "/api/workflow-runs/nope/chat-targets", "", nil))

	var targets []cp.ChatTargetView
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/workflow-runs/i/chat-targets", "", &targets))
	require.Equal(t, []cp.ChatTargetView{
		{WorkflowRunID: "i", Node: "lost", Number: 1},
		{WorkflowRunID: "i", Node: "plan", Number: 1},
		{WorkflowRunID: "k", Node: "dev", Number: 2, Subject: "org/api#1"},
	}, targets)
}
