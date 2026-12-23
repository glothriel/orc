package handlers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/worker/handlers"
	"orc/internal/worker/skills"
)

type agentMocks struct {
	agent   *mocks.MockAgents
	session *mocks.MockAgentSession
	results *mocks.MockResultCollector
	sink    *mocks.MockProgressSink
}

func newAgentMocks(t *testing.T) agentMocks {
	ctrl := gomock.NewController(t)
	m := agentMocks{mocks.NewMockAgents(ctrl), mocks.NewMockAgentSession(ctrl), mocks.NewMockResultCollector(ctrl),
		mocks.NewMockProgressSink(ctrl)}
	m.sink.EXPECT().Emit(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	return m
}

const agentJobParams = `{"agent":"claude","prompt_parts":{"role":"ROLE","node":"NODE","contract":"CONTRACT"},"verdicts":["approve"],"session_id":"s-1","commit_message":"n#1"}`

func TestAgentHandler(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rules.md"), []byte("RULES"), 0o600))
	ws := core.WorkspaceDir{Path: dir, Root: dir, Repos: []core.RepoDir{{Repo: "org/api", Branch: "b", Path: dir, ReadOnly: true, Manifest: core.RepoManifest{Rules: "rules.md"}}}}
	job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(agentJobParams)}

	t.Run("reminder then result", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", core.ResultContract{Verdicts: []string{"approve"}}).Return(nil)
		m.results.EXPECT().Forget("i/n/1")
		m.agent.EXPECT().Open(gomock.Any(), core.AgentSpec{Agent: "claude", Sandbox: sbs.sb, Cwd: dir, Env: map[string]string{"ANTHROPIC_API_KEY": "tok", "ORC_WORKSPACE": ws.Root}, SessionID: "s-1", MCP: []core.MCPServer{fakeMCP()}}).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), "ROLE\n\nRULES\n\nNODE\n\nCONTRACT", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{}, false)
		m.session.EXPECT().Prompt(gomock.Any(), "REMIND", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Verdict: "approve", Summary: "ok", Fields: map[string]any{"n": 1.0, "session_id": "forged", "prompt": "forged"}}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, []string{"i"}, sbs.ids, "the workflow run's sandbox")
		require.Zero(t, sbs.sb.destroyed, "the sandbox stays the workflow run's")
		require.Equal(t, []core.JobGrant{{Job: "i/n/1", Tools: true, Repos: []string{"org/api"}, Access: map[string]map[string]any{"git": {}}}}, sbs.sb.granted)
		require.Equal(t, []string{"tok"}, sbs.sb.revoked)
		require.Equal(t, []string{"i {i/n/1  [] map[git:map[]] true [org/api]}", "i {i/n/1  [] map[git:map[]] true [org/api]}"}, sbs.execs, "rules and the commit: no push for a read-only repository")
		require.Equal(t, 2, sbs.done)
		require.Equal(t, core.JobResult{Status: core.JobOK, Port: "approve", Output: map[string]any{
			"verdict": "approve", "summary": "ok", "n": 1.0, "session_id": "s-1", "chat_session_id": "snap-1", "prompt": "ROLE\n\nRULES\n\nNODE\n\nCONTRACT"}}, res)
	})
	t.Run("fork opens a new session from the source", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		forked := job
		forked.Params = json.RawMessage(`{"agent":"claude","prompt_parts":{"role":"ROLE","node":"NODE","contract":"CONTRACT"},"verdicts":["approve"],"session_id":"s-1","fork":true,"commit_message":"n#1"}`)
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).Return(nil)
		m.results.EXPECT().Forget("i/n/1")
		m.agent.EXPECT().Open(gomock.Any(), core.AgentSpec{Agent: "claude", Sandbox: sbs.sb, Cwd: dir, Env: map[string]string{"ANTHROPIC_API_KEY": "tok", "ORC_WORKSPACE": ws.Root}, ForkFrom: "s-1", MCP: []core.MCPServer{fakeMCP()}}).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Verdict: "approve", Summary: "ok"}, true)
		m.session.EXPECT().ID().Return("s-2")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, forked, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, "s-2", res.Output["session_id"])
	})
	t.Run("orc paragraph comes first", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		withOrc := job
		withOrc.Params = json.RawMessage(`{"agent":"claude","prompt_parts":{"orc":"ORC","role":"ROLE","node":"NODE","contract":"CONTRACT"},"verdicts":["approve"],"session_id":"s-1","commit_message":"n#1"}`)
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).Return(nil)
		m.results.EXPECT().Forget("i/n/1")
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), "ORC\n\nROLE\n\nRULES\n\nNODE\n\nCONTRACT", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Verdict: "approve", Summary: "ok"}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withOrc, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, "ORC\n\nROLE\n\nRULES\n\nNODE\n\nCONTRACT", res.Output["prompt"])
	})
	t.Run("agent proxies are granted", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", core.ResultContract{Verdicts: []string{"approve"}}).Return(nil)
		m.results.EXPECT().Forget("i/n/1")
		m.agent.EXPECT().Open(gomock.Any(), core.AgentSpec{Agent: "claude", Sandbox: sbs.sb, Cwd: dir, Env: map[string]string{"ANTHROPIC_API_KEY": "tok", "ORC_WORKSPACE": ws.Root}, SessionID: "s-1", MCP: []core.MCPServer{fakeMCP()}}).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), "ROLE\n\nRULES\n\nNODE\n\nCONTRACT", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{}, false)
		m.session.EXPECT().Prompt(gomock.Any(), "REMIND", m.sink).Return(nil)
		m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Verdict: "approve", Summary: "ok", Fields: map[string]any{"n": 1.0, "session_id": "forged", "prompt": "forged"}}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		withAccess := job
		withAccess.Params = json.RawMessage(`{"agent":"claude","prompt_parts":{"role":"ROLE","node":"NODE","contract":"CONTRACT"},"verdicts":["approve"],"session_id":"s-1","commit_message":"n#1","access":{"anthropic":{"n":"node"},"oci/x":{"k":"v"}},"tools":{}}`)
		agentAccess := map[string]map[string]map[string]any{"claude": {"anthropic": {"a": 1.0}}, "other": {"x": {}}}
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, agentAccess, handlers.SkillSet{}).Handle(ctx, withAccess, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, []string{"i"}, sbs.ids, "the workflow run's sandbox")
		require.Zero(t, sbs.sb.destroyed, "the sandbox stays the workflow run's")
		require.Equal(t, []core.JobGrant{{Job: "i/n/1", Tools: true, Repos: []string{"org/api"}, Access: map[string]map[string]any{"git": {}, "anthropic": {"n": "node"}, "oci/x": {"k": "v"}}}}, sbs.sb.granted)
		require.Equal(t, []string{"tok"}, sbs.sb.revoked)
		require.Equal(t, core.JobResult{Status: core.JobOK, Port: "approve", Output: map[string]any{
			"verdict": "approve", "summary": "ok", "n": 1.0, "session_id": "s-1", "chat_session_id": "snap-1", "prompt": "ROLE\n\nRULES\n\nNODE\n\nCONTRACT"}}, res)
	})
	t.Run("model", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		withModel := job
		withModel.Params = json.RawMessage(strings.Replace(agentJobParams, `"commit_message"`, `"model":"opus","commit_message"`, 1))
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, spec core.AgentSpec) (core.AgentSession, error) {
			require.Equal(t, "opus", spec.Model)
			return m.session, nil
		})
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), m.sink).Return(nil)
		m.results.EXPECT().Take(gomock.Any()).Return(core.AgentResult{Verdict: "approve"}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap-1", nil)
		m.session.EXPECT().Close().Return(nil)
		_, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withModel, ws, m.sink)
		require.NoError(t, err)
	})
	t.Run("no result", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)
		m.results.EXPECT().Take(gomock.Any()).Return(core.AgentResult{}, false).Times(2)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("", errors.New("fork failed"))
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no submit_result")
		require.NotContains(t, res.Output, "chat_session_id", "a failed snapshot does not fail the job")
	})
	t.Run("open fails", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(nil, core.ErrAffinityLost)
		sbs := newFakeSandboxes()
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "affinity lost")
		require.Equal(t, []string{"tok"}, sbs.sb.revoked, "the grant goes when the agent does not open")
	})
	t.Run("sandbox fails", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := &fakeSandboxes{failErr: errors.New("no kvm")}
		res, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "REMIND", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no kvm")
	})
	t.Run("limit with on_limit", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		reset := time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(fmt.Errorf("prompt: %w", &core.RateLimitError{ResetsAt: reset, Type: "five_hour"}))
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Close().Return(nil)
		limited := job
		limited.Params = json.RawMessage(strings.Replace(agentJobParams, `"commit_message"`, `"on_limit":true,"commit_message"`, 1))
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, limited, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobOK, res.Status)
		require.Equal(t, "limit", res.Port)
		require.Equal(t, "2026-12-07T15:30:00Z", res.Output["resets_at"])
		require.Equal(t, "five_hour", res.Output["limit_type"])
		require.Equal(t, "s-1", res.Output["session_id"])
	})
	t.Run("limit without on_limit", func(t *testing.T) {
		m := newAgentMocks(t)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(&core.RateLimitError{Type: "five_hour"})
		m.session.EXPECT().Close().Return(nil)
		m.session.EXPECT().ID().Return("s1").AnyTimes()
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Equal(t, "s1", res.Output["session_id"])
	})
	t.Run("errors", func(t *testing.T) {
		m := newAgentMocks(t)
		_, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, core.Job{Params: json.RawMessage(`[`)}, ws, m.sink)
		require.Error(t, err)
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("bad schema"))
		_, err = handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.ErrorContains(t, err, "bad schema")
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("agent died"))
		m.session.EXPECT().Close().Return(nil)
		m.session.EXPECT().ID().Return("s1").AnyTimes()
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "agent died")
		require.Equal(t, "s1", res.Output["session_id"])
	})
}

// fakeSandboxes hands out one sandbox and records its life.
type fakeSandboxes struct {
	sb        *fakeSandbox
	ids       []string
	execs     []string
	done      int
	released  []string
	succeeded []bool
	failErr   error
}

type fakeSandbox struct {
	core.Sandbox
	destroyed int
	granted   []core.JobGrant
	revoked   []string
}

// fakeGrant is the grant of every fakeSandbox, fakeMCP its MCP server.
func fakeGrant() core.SandboxGrant {
	return core.SandboxGrant{Token: "tok", ToolServerURL: "http://10.0.0.1:7", Env: map[string]string{"ANTHROPIC_API_KEY": "tok"}}
}

func fakeMCP() core.MCPServer {
	return core.MCPServer{Name: "orc", URL: "http://10.0.0.1:7", Headers: map[string]string{"Authorization": "Bearer tok"}}
}

func (f *fakeSandbox) Grant(access core.JobGrant) (core.SandboxGrant, error) {
	f.granted = append(f.granted, access)
	return fakeGrant(), nil
}

func (f *fakeSandbox) Revoke(token string) { f.revoked = append(f.revoked, token) }

func (f *fakeSandbox) Destroy(context.Context) error {
	f.destroyed++
	return nil
}

func (f *fakeSandboxes) BeginJob(ctx context.Context, _, _ string, _ map[string]string) (context.Context, func()) {
	return ctx, func() {}
}

func newFakeSandboxes() *fakeSandboxes { return &fakeSandboxes{sb: &fakeSandbox{}} }

func (f *fakeSandboxes) Sandbox(_ context.Context, workflowRunID string) (core.GatewaySandbox, error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	f.ids = append(f.ids, workflowRunID)
	return f.sb, nil
}

// Exec runs the worker's commands on the host and records their access.
func (f *fakeSandboxes) Exec(_ context.Context, workflowRunID string, access core.JobGrant) (core.Exec, func(), error) {
	if f.failErr != nil {
		return nil, nil, f.failErr
	}
	f.execs = append(f.execs, workflowRunID+" "+fmt.Sprint(access))
	return localExec{}, func() { f.done++ }, nil
}

// localExec runs commands on the host.
type localExec struct{}

func (localExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	cmd.Dir = spec.Dir
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := core.ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}

func (f *fakeSandboxes) ExecWithoutPluginSetup(ctx context.Context, workflowRunID string, access core.JobGrant) (core.Exec, func(), error) {
	return f.Exec(ctx, workflowRunID, access)
}

func (f *fakeSandboxes) Grant(ctx context.Context, workflowRunID string, access core.JobGrant) (core.GatewaySandbox, core.SandboxGrant, error) {
	sb, err := f.Sandbox(ctx, workflowRunID)
	if err != nil {
		return nil, core.SandboxGrant{}, err
	}
	grant, err := sb.Grant(access)
	return sb, grant, err
}

func (f *fakeSandboxes) Release(_ context.Context, workflowRunID string, succeeded bool) error {
	f.released = append(f.released, workflowRunID)
	f.succeeded = append(f.succeeded, succeeded)
	return nil
}

type fakeTool struct {
	err error
	// effect is recorded by the tool
	effect *core.Effect
}

func (fakeTool) Name() string      { return "fake" }
func (fakeTool) Proxies() []string { return nil }
func (f fakeTool) MCPTools(json.RawMessage) ([]core.MCPTool, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []core.MCPTool{{Name: "fake_tool", Call: func(ctx context.Context, _ json.RawMessage) (string, error) {
		if f.effect != nil {
			core.RecordEffect(ctx, *f.effect)
		}
		return "ok", nil
	}}}, nil
}

func TestAgentHandlerTools(t *testing.T) {
	ctx := context.Background()
	ws := core.WorkspaceDir{Path: t.TempDir(), Root: t.TempDir()}
	withCaps := func(caps string) core.Job {
		return core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(`{"agent":"claude","tools":` + caps + `}`)}
	}
	t.Run("unknown tool", func(t *testing.T) {
		m := newAgentMocks(t)
		sbs := newFakeSandboxes()
		res, err := handlers.NewAgent(m.agent, sbs, m.results, handlers.StaticTools(map[string]core.Tool{}), "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"ghost":{}}`), ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, core.JobFailed, res.Status)
		require.Equal(t, "failed", res.Port)
		require.Contains(t, res.Error, `unknown tool "ghost"`)
	})
	t.Run("tool of a dropped plugin", func(t *testing.T) {
		m := newAgentMocks(t)
		lookup := func(name string) (core.Tool, error) {
			return nil, fmt.Errorf("tool %q: the plugin %q is not loaded on this worker", name, "loki")
		}
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, lookup, "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"loki.logs":{}}`), ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, "failed", res.Port)
		require.Contains(t, res.Error, `the plugin "loki" is not loaded on this worker`)
	})
	t.Run("rejected parameters", func(t *testing.T) {
		m := newAgentMocks(t)
		caps := map[string]core.Tool{"fake": fakeTool{err: errors.New("bad repo")}}
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, handlers.StaticTools(caps), "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"fake":{}}`), ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, "failed", res.Port)
		require.Contains(t, res.Error, "bad repo")
	})
	t.Run("tool clash", func(t *testing.T) {
		m := newAgentMocks(t)
		caps := map[string]core.Tool{"fake": fakeTool{}}
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).Return(core.ErrInvalidTools)
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, handlers.StaticTools(caps), "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"fake":{}}`), ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, "failed", res.Port)
	})
	t.Run("tool effects reach the output", func(t *testing.T) {
		m := newAgentMocks(t)
		eff := core.Effect{Kind: core.EffectKindIssue, Label: "Comment added to jira:K-1"}
		caps := map[string]core.Tool{"fake": fakeTool{effect: &eff}}
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).DoAndReturn(func(ctx context.Context, _ string, c core.ResultContract) error {
			_, err := c.Tools[0].Call(ctx, nil)
			return err
		})
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)
		m.results.EXPECT().Take(gomock.Any()).Return(core.AgentResult{}, false).Times(2)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("", nil)
		m.session.EXPECT().Close().Return(nil)
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, handlers.StaticTools(caps), "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"fake":{}}`), ws, m.sink)
		require.NoError(t, err)
		require.Equal(t, []core.Effect{eff}, res.Output["effects"])
	})
	t.Run("tools reach the contract", func(t *testing.T) {
		m := newAgentMocks(t)
		caps := map[string]core.Tool{"fake": fakeTool{}}
		m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, c core.ResultContract) error {
			require.Len(t, c.Tools, 1)
			require.Equal(t, "fake_tool", c.Tools[0].Name)
			return core.ErrInvalidTools
		})
		_, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, handlers.StaticTools(caps), "R", handlers.Base{GitProxy: "git"}, nil, handlers.SkillSet{}).Handle(ctx, withCaps(`{"fake":{}}`), ws, m.sink)
		require.NoError(t, err)
	})
}

func TestReleaseHandlerOwner(t *testing.T) {
	ctx := context.Background()
	ws := mocks.NewMockWorkspaces(gomock.NewController(t))
	sbs := &fakeSandboxes{}
	h := handlers.NewRelease(ws, sbs)

	// a child cleans its own workspace and keeps the sandbox
	ws.EXPECT().Release(ctx, "root", "root/c").Return(nil)
	_, err := h.Handle(ctx, core.Job{WorkflowRunID: "root/c", SandboxRunID: "root"}, core.WorkspaceDir{}, nil)
	require.NoError(t, err)
	require.Empty(t, sbs.released)

	// the owner destroys it; an empty owner is the run itself
	ws.EXPECT().Release(ctx, "root", "root").Return(nil).Times(2)
	_, err = h.Handle(ctx, core.Job{WorkflowRunID: "root", SandboxRunID: "root"}, core.WorkspaceDir{}, nil)
	require.NoError(t, err)
	_, err = h.Handle(ctx, core.Job{WorkflowRunID: "root"}, core.WorkspaceDir{}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"root", "root"}, sbs.released)
	require.Equal(t, []bool{false, false}, sbs.succeeded, "no outcome: the caches are discarded")

	// only a workflow run that ended success returns the caches
	ws.EXPECT().Release(ctx, "root", "root").Return(nil).Times(2)
	for _, st := range []core.WorkflowRunStatus{core.WorkflowRunSuccess, core.WorkflowRunFailed} {
		_, err = h.Handle(ctx, core.Job{WorkflowRunID: "root", Outcome: st}, core.WorkspaceDir{}, nil)
		require.NoError(t, err)
	}
	require.Equal(t, []bool{false, false, true, false}, sbs.succeeded)
}

func TestJobExecGrantsGitAndToolServerOnly(t *testing.T) {
	sbs := newFakeSandboxes()
	sink := newAgentMocks(t).sink
	f := core.Job{ID: "i/c/1", WorkflowRunID: "i", Params: json.RawMessage(`{"cmd":"true"}`)}
	_, err := handlers.NewShell(sbs, handlers.Base{GitProxy: "git"}).Handle(context.Background(), f, core.WorkspaceDir{Path: t.TempDir(), Repos: []core.RepoDir{{Repo: "org/api", Branch: "b", Path: t.TempDir()}}}, sink)
	require.NoError(t, err)
	require.Equal(t, []string{"i {i/c/1  [] map[git:map[]] true [org/api]}"}, sbs.execs, "no model proxy")
}

// eventSink collects the job events of a handler.
type eventSink struct{ events []recordedEvent }

type recordedEvent struct {
	kind string
	data any
}

func (s *eventSink) Emit(_ context.Context, kind string, data any) error {
	s.events = append(s.events, recordedEvent{kind, data})
	return nil
}

func TestShellGrantsParamsAccessOnlyAndEmitsGrant(t *testing.T) {
	sbs := newFakeSandboxes()
	sink := &eventSink{}
	ws := core.WorkspaceDir{Path: t.TempDir(), Repos: []core.RepoDir{{Repo: "org/api", Branch: "b", Path: t.TempDir()}, {Repo: "org/lib", Path: t.TempDir(), ReadOnly: true}}}
	run := func(id, params string) {
		f := core.Job{ID: id, WorkflowRunID: "i", Params: json.RawMessage(params)}
		_, err := handlers.NewShell(sbs, handlers.Base{GitProxy: "git"}).Handle(context.Background(), f, ws, sink)
		require.NoError(t, err)
	}
	// the agent's access is not a shell job's: it has none but the params'
	run("i/a/1", `{"cmd":"true","access":{"oci/x":{"k":"v"}}}`)
	run("i/b/1", `{"cmd":"true"}`)
	require.Equal(t, []string{
		"i {i/a/1  [] map[git:map[] oci/x:map[k:v]] true [org/api org/lib]}",
		"i {i/b/1  [] map[git:map[]] true [org/api org/lib]}",
	}, sbs.execs, "no inheritance between jobs")
	var grants []any
	for _, e := range sink.events {
		if e.kind == "grant" {
			grants = append(grants, e.data)
		}
	}
	require.Equal(t, []any{
		map[string]any{"access": map[string]map[string]any{"oci/x": {"k": "v"}}, "tools": []string{}},
		map[string]any{"access": map[string]map[string]any{}, "tools": []string{}},
	}, grants)
}

func TestAgentGrantEventAndNoInheritance(t *testing.T) {
	ctx := context.Background()
	sbs := newFakeSandboxes()
	ws := core.WorkspaceDir{Path: t.TempDir(), Root: t.TempDir(), Repos: []core.RepoDir{{Repo: "org/api", Path: t.TempDir(), ReadOnly: true}}}
	m := newAgentMocks(t)
	sink := &eventSink{}
	m.results.EXPECT().Expect(gomock.Any(), "i/n/1", gomock.Any()).Return(nil)
	m.results.EXPECT().Forget("i/n/1")
	m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).Return(m.session, nil)
	m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), sink).Return(nil)
	m.results.EXPECT().Take("i/n/1").Return(core.AgentResult{Summary: "ok"}, true)
	m.session.EXPECT().ID().Return("s")
	m.session.EXPECT().Snapshot(gomock.Any()).Return("", nil)
	m.session.EXPECT().Close().Return(nil)
	job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(`{"agent":"claude","prompt_parts":{"node":"N"},"access":{"oci/x":{}}}`)}
	_, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "R", handlers.Base{GitProxy: "git"}, map[string]map[string]map[string]any{"claude": {"anthropic": {}}}, handlers.SkillSet{}).Handle(ctx, job, ws, sink)
	require.NoError(t, err)
	require.Equal(t, []core.JobGrant{{Job: "i/n/1", Tools: true, Repos: []string{"org/api"}, Access: map[string]map[string]any{"git": {}, "anthropic": {}, "oci/x": {}}}}, sbs.sb.granted)
	require.Contains(t, sink.events, recordedEvent{"grant", map[string]any{
		"access": map[string]map[string]any{"anthropic": {}, "oci/x": {}}, "tools": []string{}}})
	// the next job in the sandbox does not inherit it
	_, err = handlers.NewShell(sbs, handlers.Base{GitProxy: "git"}).Handle(ctx, core.Job{ID: "i/s/1", WorkflowRunID: "i", Params: json.RawMessage(`{"cmd":"true"}`)}, ws, sink)
	require.NoError(t, err)
	require.Equal(t, "i {i/s/1  [] map[git:map[]] true [org/api]}", sbs.execs[len(sbs.execs)-1])
}

// TestAgentDefault: a job that names no agent gets the worker's default agent,
// with its access; a chat too.
func TestAgentDefault(t *testing.T) {
	ws := core.WorkspaceDir{Path: t.TempDir()}
	base := handlers.Base{GitProxy: "git", DefaultAgent: "codex"}
	access := map[string]map[string]map[string]any{"claude": {"anthropic": {}}, "codex": {"openai": {}}}
	open := func(_ context.Context, spec core.AgentSpec) (core.AgentSession, error) {
		require.Equal(t, "codex", spec.Agent)
		return nil, errors.New("stop")
	}
	m := newAgentMocks(t)
	m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	m.results.EXPECT().Forget(gomock.Any())
	m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).DoAndReturn(open).Times(2)
	sbs := newFakeSandboxes()
	_, err := handlers.NewAgent(m.agent, sbs, m.results, nil, "R", base, access, handlers.SkillSet{}).
		Handle(context.Background(), core.Job{ID: "j", Params: json.RawMessage(`{"prompt_parts":{"node":"N"}}`)}, ws, &eventSink{})
	require.NoError(t, err)
	_, err = handlers.NewChat(m.agent, sbs, &chatTools{}, &chatSnaps{ws: ws}, &feedback{}, base, access).
		Handle(context.Background(), chatJob(handlers.ChatParams{ChatID: "c", Text: "hi"}), core.WorkspaceDir{}, &eventSink{})
	require.NoError(t, err)
	require.Len(t, sbs.sb.granted, 2)
	for _, a := range sbs.sb.granted {
		require.Contains(t, a.Access, "openai")
		require.NotContains(t, a.Access, "anthropic")
	}
}

func TestAgentSkills(t *testing.T) {
	ctx := context.Background()
	layout := func(a string) (core.SkillLayout, bool) {
		if a == "claude" {
			return core.SkillLayout{WriteDir: ".claude/skills", ReadDirs: []string{".claude/skills"}}, true
		}
		return core.SkillLayout{}, false
	}
	skill := core.Skill{Name: "review", Files: map[string]string{"SKILL.md": "---\nname: review\ndescription: d\n---\nbody\n"}}
	setup := func(t *testing.T) (string, core.WorkspaceDir) {
		dir := t.TempDir()
		require.NoError(t, exec.Command("git", "init", "-q", dir).Run())
		return dir, core.WorkspaceDir{Path: dir, Root: dir, Repos: []core.RepoDir{{Repo: "org/api", Branch: "b", Path: dir}}}
	}
	run := func(t *testing.T, m agentMocks, set handlers.SkillSet, job core.Job, ws core.WorkspaceDir) core.JobResult {
		res, err := handlers.NewAgent(m.agent, newFakeSandboxes(), m.results, nil, "R", handlers.Base{GitProxy: "git"}, nil, set).Handle(ctx, job, ws, m.sink)
		require.NoError(t, err)
		return res
	}

	t.Run("in place at Open, removed after", func(t *testing.T) {
		dir, ws := setup(t)
		m := newAgentMocks(t)
		job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(agentJobParams), SkillNames: []string{"review"}, Skills: []core.Skill{skill}}
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		m.agent.EXPECT().Open(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, core.AgentSpec) (core.AgentSession, error) {
			b, err := os.ReadFile(filepath.Join(dir, ".claude/skills/review/SKILL.md"))
			require.NoError(t, err)
			require.Equal(t, skill.Files["SKILL.md"], string(b))
			return m.session, nil
		})
		m.session.EXPECT().Prompt(gomock.Any(), gomock.Any(), m.sink).Return(nil)
		m.results.EXPECT().Take(gomock.Any()).Return(core.AgentResult{Verdict: "approve"}, true)
		m.session.EXPECT().ID().Return("s-1")
		m.session.EXPECT().Snapshot(gomock.Any()).Return("snap", nil)
		m.session.EXPECT().Close().Return(nil)
		res := run(t, m, handlers.SkillSet{Layout: layout, Loader: skills.Loader{}}, job, ws)
		require.Equal(t, core.JobOK, res.Status)
		require.NoDirExists(t, filepath.Join(dir, ".claude/skills/review"))
	})
	t.Run("unknown name fails the job", func(t *testing.T) {
		_, ws := setup(t)
		m := newAgentMocks(t)
		job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(agentJobParams), SkillNames: []string{"ghost"}}
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		res := run(t, m, handlers.SkillSet{Layout: layout, Loader: skills.Loader{}}, job, ws)
		require.Equal(t, core.JobFailed, res.Status)
		require.Equal(t, "failed", res.Port)
		require.Contains(t, res.Error, "ghost")
	})
	t.Run("agent without layout fails the job", func(t *testing.T) {
		_, ws := setup(t)
		m := newAgentMocks(t)
		job := core.Job{ID: "i/n/1", WorkflowRunID: "i", Params: json.RawMessage(agentJobParams), SkillNames: []string{"review"}, Skills: []core.Skill{skill}}
		m.results.EXPECT().Expect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		m.results.EXPECT().Forget(gomock.Any())
		res := run(t, m, handlers.SkillSet{Layout: func(string) (core.SkillLayout, bool) { return core.SkillLayout{}, false }, Loader: skills.Loader{}}, job, ws)
		require.Equal(t, core.JobFailed, res.Status)
		require.Contains(t, res.Error, "no skill layout")
	})
}
