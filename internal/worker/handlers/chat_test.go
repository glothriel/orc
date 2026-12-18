package handlers_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/worker/handlers"
)

type chatTools struct {
	send   func(context.Context, string) (string, error)
	forgot string
	err    error
}

func (c *chatTools) ExpectChat(_ context.Context, _ string, send func(context.Context, string) (string, error)) error {
	c.send = send
	return c.err
}

func (c *chatTools) Forget(jobID string) { c.forgot = jobID }

type chatSnaps struct {
	ws  core.WorkspaceDir
	err error
	got core.WorkspaceRef
	key string
}

func (c *chatSnaps) ChatSnapshot(_ context.Context, _, _, key string, ref core.WorkspaceRef) (core.WorkspaceDir, error) {
	c.key = key
	c.got = ref
	return c.ws, c.err
}

type feedback struct {
	mu   sync.Mutex
	sent []string
}

func (f *feedback) SendFeedback(_ context.Context, jobID, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, jobID+": "+text)
	return "sent", nil
}

// recordingSink records events.
type recordingSink struct {
	mu    sync.Mutex
	kinds []string
}

func (r *recordingSink) Emit(_ context.Context, kind string, _ any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds = append(r.kinds, kind)
	return nil
}

func chatJob(p handlers.ChatParams) core.Job {
	b, _ := json.Marshal(p)
	return core.Job{ID: "chat/c/1", WorkflowRunID: p.WorkflowRunID, Kind: "agent.chat", Params: b}
}

func TestChatHandler(t *testing.T) {
	ctx := context.Background()
	repos := []core.RepoRef{{Repo: "org/specs", Branch: "spec/1", ReadOnly: true}, {Repo: "org/api", ReadOnly: true}}
	ws := core.WorkspaceDir{Path: "/chats/c", Root: "/chats/c", Repos: []core.RepoDir{
		{Repo: "org/specs", Branch: "spec/1", Path: "/chats/c/org__specs", ReadOnly: true},
		{Repo: "org/api", Path: "/chats/c/org__api", ReadOnly: true, Manifest: core.RepoManifest{Base: "main"}}}}

	t.Run("first turn forks the snapshot", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		agent, session := mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl)
		sbs := newFakeSandboxes()
		tools, snaps, fb, sink := &chatTools{}, &chatSnaps{ws: ws}, &feedback{}, &recordingSink{}
		agent.EXPECT().Open(gomock.Any(), core.AgentSpec{Agent: "claude", Sandbox: sbs.sb, Cwd: "/chats/c", Env: map[string]string{"ANTHROPIC_API_KEY": "tok", "ORC_WORKSPACE": ws.Root}, ForkFrom: "snap-1", MCP: []core.MCPServer{fakeMCP()}}).Return(session, nil)
		session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, text string, s core.ProgressSink) error {
			require.Contains(t, text, "side chat")
			require.Contains(t, text, "read-only snapshot")
			require.Contains(t, text, "org/specs (spec/1) org/api (main)")
			require.Contains(t, text, core.SendToWorkflowTool)
			require.Contains(t, text, "Why Postgres?")
			msg, err := tools.send(ctx, "use SQLite")
			require.NoError(t, err)
			require.Equal(t, "sent", msg)
			require.NoError(t, s.Emit(ctx, "agent_message", map[string]any{"content": map[string]any{"text": "Because "}}))
			return s.Emit(ctx, "agent_message", map[string]any{"content": map[string]any{"text": "of writers."}})
		})
		session.EXPECT().ID().Return("chat-session")
		session.EXPECT().Close().Return(nil)
		res, err := handlers.NewChat(agent, sbs, tools, snaps, fb, handlers.Base{GitProxy: "git"}, nil).Handle(ctx, chatJob(handlers.ChatParams{
			ChatID: "c", WorkflowRunID: "i", Agent: "claude", ForkFrom: "snap-1", Text: "Why Postgres?", Repos: repos}), core.WorkspaceDir{}, sink)
		require.NoError(t, err)
		require.Equal(t, core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{"session_id": "chat-session", "reply": "Because of writers."}}, res)
		require.Equal(t, core.WorkspaceRef{Repos: repos}, snaps.got)
		require.Equal(t, []string{"user_message", "grant", "agent_message", "agent_message"}, sink.kinds)
		require.Equal(t, []string{"chat/c/1: use SQLite"}, fb.sent)
		require.Equal(t, "chat/c/1", tools.forgot)
		require.Equal(t, []string{"i"}, sbs.ids, "the chat runs in its workflow run's sandbox")
		require.Equal(t, []string{"tok"}, sbs.sb.revoked)
	})

	t.Run("later turn loads the chat session", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		agent, session := mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl)
		sbs := newFakeSandboxes()
		agent.EXPECT().Open(gomock.Any(), core.AgentSpec{Agent: "claude", Sandbox: sbs.sb, Cwd: "/chats/c", Env: map[string]string{"ANTHROPIC_API_KEY": "tok", "ORC_WORKSPACE": ws.Root}, SessionID: "chat-session", MCP: []core.MCPServer{fakeMCP()}}).Return(session, nil)
		session.EXPECT().Prompt(gomock.Any(), "And now?", gomock.Any()).Return(nil)
		session.EXPECT().ID().Return("chat-session")
		session.EXPECT().Close().Return(nil)
		res, err := handlers.NewChat(agent, sbs, &chatTools{}, &chatSnaps{ws: ws}, &feedback{}, handlers.Base{GitProxy: "git"}, nil).Handle(ctx, chatJob(handlers.ChatParams{
			ChatID: "c", Agent: "claude", ForkFrom: "snap-1", SessionID: "chat-session", Text: "And now?", Repos: repos}), core.WorkspaceDir{}, &recordingSink{})
		require.NoError(t, err)
		require.Equal(t, core.JobOK, res.Status)
	})

	t.Run("history and snapshot key", func(t *testing.T) {
		for _, withSession := range []bool{false, true} {
			ctrl := gomock.NewController(t)
			agent, session := mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl)
			sbs := newFakeSandboxes()
			snaps := &chatSnaps{ws: ws}
			agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(session, nil)
			session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, text string, _ core.ProgressSink) error {
				if withSession {
					require.Equal(t, "Now?", text)
				} else {
					require.Contains(t, text, "[node run #1, 2026-12-11T10:00:00Z]")
					require.Contains(t, text, "The human wrote: Why?")
					require.Contains(t, text, "You answered: Because.")
					require.Contains(t, text, "node run #2")
					require.Contains(t, text, "Now?")
				}
				return nil
			})
			session.EXPECT().ID().Return("s")
			session.EXPECT().Close().Return(nil)
			p := handlers.ChatParams{ChatID: "c", Agent: "claude", ForkFrom: "snap", Number: 2, Text: "Now?", Repos: repos,
				History: []handlers.ChatTurn{{Number: 1, Text: "Why?", Reply: "Because.", At: "2026-12-11T10:00:00Z"}}}
			if withSession {
				p.SessionID = "chat-session"
			}
			_, err := handlers.NewChat(agent, sbs, &chatTools{}, snaps, &feedback{}, handlers.Base{GitProxy: "git"}, nil).Handle(ctx, chatJob(p), core.WorkspaceDir{}, &recordingSink{})
			require.NoError(t, err)
			require.Equal(t, "c-2", snaps.key)
		}
	})

	t.Run("failures", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		agent, session := mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl)
		sbs := newFakeSandboxes()
		h := func(tools *chatTools, snaps *chatSnaps) *handlers.Chat {
			return handlers.NewChat(agent, sbs, tools, snaps, &feedback{}, handlers.Base{GitProxy: "git"}, nil)
		}
		job := chatJob(handlers.ChatParams{ChatID: "c", Agent: "claude", ForkFrom: "snap-1", Text: "hi", Repos: repos})

		_, err := h(&chatTools{}, &chatSnaps{ws: ws}).Handle(ctx, core.Job{Params: json.RawMessage(`[`)}, core.WorkspaceDir{}, &recordingSink{})
		require.Error(t, err)
		res, err := h(&chatTools{}, &chatSnaps{err: errors.New("no clone")}).Handle(ctx, job, core.WorkspaceDir{}, &recordingSink{})
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no clone")
		_, err = h(&chatTools{err: errors.New("socket")}, &chatSnaps{ws: ws}).Handle(ctx, job, core.WorkspaceDir{}, &recordingSink{})
		require.ErrorContains(t, err, "socket")
		agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(nil, core.ErrAffinityLost)
		res, err = h(&chatTools{}, &chatSnaps{ws: ws}).Handle(ctx, job, core.WorkspaceDir{}, &recordingSink{})
		require.NoError(t, err)
		require.Contains(t, res.Error, "affinity lost")
		agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(session, nil)
		session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("agent died"))
		session.EXPECT().Close().Return(nil)
		_, err = h(&chatTools{}, &chatSnaps{ws: ws}).Handle(ctx, job, core.WorkspaceDir{}, &recordingSink{})
		require.ErrorContains(t, err, "agent died")
	})
}

// wakingSandboxes reports a wake-up the way the pool does when the
// chat's sandbox sleeps.
type wakingSandboxes struct{ *fakeSandboxes }

func (w wakingSandboxes) Sandbox(ctx context.Context, id string) (core.GatewaySandbox, error) {
	core.SandboxState(ctx, core.SandboxStateWaking, "")
	return w.fakeSandboxes.Sandbox(ctx, id)
}

func TestChatWakesSleepingSandbox(t *testing.T) {
	var states []string
	ctx := core.WithSandboxState(context.Background(), func(s, _ string) { states = append(states, s) })
	ctrl := gomock.NewController(t)
	agent, session := mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl)
	agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(session, nil)
	session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	session.EXPECT().ID().Return("s")
	session.EXPECT().Close().Return(nil)
	sbs := wakingSandboxes{newFakeSandboxes()}
	res, err := handlers.NewChat(agent, sbs, &chatTools{}, &chatSnaps{}, &feedback{}, handlers.Base{GitProxy: "git"}, nil).Handle(ctx,
		chatJob(handlers.ChatParams{ChatID: "c", WorkflowRunID: "i", Agent: "claude", SessionID: "s", Text: "hi"}), core.WorkspaceDir{}, &recordingSink{})
	require.NoError(t, err)
	require.Equal(t, core.JobOK, res.Status)
	require.Equal(t, []string{core.SandboxStateWaking}, states)
}

func (w wakingSandboxes) Grant(ctx context.Context, id string, access core.SandboxAccess) (core.GatewaySandbox, core.SandboxGrant, error) {
	sb, err := w.Sandbox(ctx, id)
	if err != nil {
		return nil, core.SandboxGrant{}, err
	}
	grant, err := sb.Grant(access)
	return sb, grant, err
}
