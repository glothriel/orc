package handlers_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/edge/handlers"
)

type agentMocks struct {
	runner  *mocks.MockAgentRunner
	session *mocks.MockAgentSession
	results *mocks.MockResultCollector
	sink    *mocks.MockProgressSink
	exec    *mocks.MockExec
}

func newAgentMocks(t *testing.T) agentMocks {
	ctrl := gomock.NewController(t)
	m := agentMocks{mocks.NewMockAgentRunner(ctrl), mocks.NewMockAgentSession(ctrl), mocks.NewMockResultCollector(ctrl),
		mocks.NewMockProgressSink(ctrl), mocks.NewMockExec(ctrl)}
	m.sink.EXPECT().Emit(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	return m
}

const agentJobParams = `{"runner":"claude","prompt_parts":{"role":"ROLE","node":"NODE","contract":"CONTRACT"},"verdicts":["approve"],"session_id":"s-1","commit_message":"n#1"}`

func TestAgentHandler(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rules.md"), []byte("RULES"), 0o600))
	ws := core.WorkspaceDir{Path: dir, Repos: []core.RepoDir{{Repo: "org/api", Branch: "b", Path: dir, ReadOnly: true, Manifest: core.RepoManifest{Rules: "rules.md"}}}}
	job := core.Job{ID: "i/n/1", Params: json.RawMessage(agentJobParams)}
	mcp := core.MCPServer{Name: "orc"}

	t.Run("reminder then result", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", core.ResultContract{Verdicts: []string{"approve"}}, gomock.Any(), "10.0.0.1:7").Return(mcp, nil)
		m.results.EXPECT().Forget("i/n/1")
		m.runner.EXPECT().Open(gomock.Any(), core.AgentSpec{Runner: "claude", Sandbox: sbs.sb, Cwd: dir, SessionID: "s-1", MCP: []core.MCPServer{mcp}}).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), "ROLE\n\nRULES\n\nNODE\n\nCONTRACT", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{}, false)
		m.session.EXPECT().Prompt(gomock.Any(), "REMIND", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Verdict: "approve", Summary: "ok", Fields: map[string]any{"n": 1.0, "session_id": "forged", "prompt": "forged"}}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.runner, sbs, m.results, m.exec, "REMIND").Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Len(t, sbs.ids, 1)
		require.Regexp(t, `^job-[0-9a-f]{16}$`, sbs.ids[0])
		require.Equal(t, 1, sbs.sb.destroyed, "the job's sandbox is destroyed with the session")
		require.Equal(t, []string{handlers.ResultService}, sbs.sb.listened)
		require.Equal(t, core.JobResult{Status: core.JobOK, Port: "approve", Output: map[string]any{
			"verdict": "approve", "summary": "ok", "n": 1.0, "session_id": "s-1", "chat_session_id": "snap-1", "prompt": "ROLE\n\nRULES\n\nNODE\n\nCONTRACT"}}, res)
	})
	t.Run("no result", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(mcp, nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.runner.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)
		m.results.EXPECT().Take(gomock.Any()).Return(core.AgentResult{}, false).Times(2)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("", errors.New("fork failed"))
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.runner, newFakeSandboxes(), m.results, m.exec, "REMIND").Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no submit_result")
		require.NotContains(t, res.Output, "chat_session_id", "a failed snapshot does not fail the job")
	})
	t.Run("open fails", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(mcp, nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.runner.EXPECT().Open(gomock.Any(), gomock.Any()).Return(nil, core.ErrAffinityLost)
		sbs := newFakeSandboxes()
		res, err := handlers.NewAgent(m.runner, sbs, m.results, m.exec, "REMIND").Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "affinity lost")
		require.Equal(t, 1, sbs.sb.destroyed, "the sandbox goes when the agent does not open")
	})
	t.Run("sandbox fails", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := &fakeSandboxes{failErr: errors.New("no kvm")}
		res, err := handlers.NewAgent(m.runner, sbs, m.results, m.exec, "REMIND").Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no kvm")
	})
	t.Run("errors", func(t *testing.T) {
		m := newAgentMocks(t)
		_, err := handlers.NewAgent(m.runner, newFakeSandboxes(), m.results, m.exec, "R").Handle(ctx, core.Job{Params: json.RawMessage(`[`)}, ws, m.sink)
		require.Error(t, err)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(core.MCPServer{}, errors.New("bad schema"))
		_, err = handlers.NewAgent(m.runner, newFakeSandboxes(), m.results, m.exec, "R").Handle(ctx, job, ws, m.sink)
		require.ErrorContains(t, err, "bad schema")
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(mcp, nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.runner.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("agent died"))
		m.session.EXPECT().Close().Return(nil)
		_, err = handlers.NewAgent(m.runner, newFakeSandboxes(), m.results, m.exec, "R").Handle(ctx, job, ws, m.sink)
		require.ErrorContains(t, err, "agent died")
	})
}

// fakeSandboxes hands out one sandbox and records its life.
type fakeSandboxes struct {
	sb      *fakeSandbox
	ids     []string
	failErr error
}

type fakeSandbox struct {
	core.Sandbox
	destroyed int
	listened  []string
}

func (f *fakeSandbox) Listen(service string) (net.Listener, string, error) {
	f.listened = append(f.listened, service)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	return lis, "10.0.0.1:7", nil
}

func (f *fakeSandbox) Destroy(context.Context) error {
	f.destroyed++
	return nil
}

func newFakeSandboxes() *fakeSandboxes { return &fakeSandboxes{sb: &fakeSandbox{}} }

func (f *fakeSandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	f.ids = append(f.ids, spec.ID)
	return f.sb, nil
}
