//go:build integration

package acp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
)

func newClient(t *testing.T) (*client, *mocks.MockProgressSink) {
	t.Helper()
	sink := mocks.NewMockProgressSink(gomock.NewController(t))
	c := &client{logger: slog.New(slog.DiscardHandler)}
	c.setSink(sink)
	return c, sink
}

// TestNoFilesOrTerminals: the client offers the agent neither; the agent
// works with its own tools inside its sandbox.
func TestNoFilesOrTerminals(t *testing.T) {
	ctx := context.Background()
	c, _ := newClient(t)
	notFound := func(err error) {
		t.Helper()
		var re *acpsdk.RequestError
		require.ErrorAs(t, err, &re)
		require.Equal(t, -32601, re.Code)
	}
	_, err := c.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{Path: "/etc/passwd"})
	notFound(err)
	_, err = c.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{Path: "/tmp/x", Content: "x"})
	notFound(err)
	_, err = c.CreateTerminal(ctx, acpsdk.CreateTerminalRequest{Command: "true"})
	notFound(err)
	_, err = c.TerminalOutput(ctx, acpsdk.TerminalOutputRequest{})
	notFound(err)
	_, err = c.WaitForTerminalExit(ctx, acpsdk.WaitForTerminalExitRequest{})
	notFound(err)
	_, err = c.KillTerminal(ctx, acpsdk.KillTerminalRequest{})
	notFound(err)
	_, err = c.ReleaseTerminal(ctx, acpsdk.ReleaseTerminalRequest{})
	notFound(err)
}

func TestUpdatesAndPermissions(t *testing.T) {
	ctx := context.Background()
	c, sink := newClient(t)
	for _, kind := range []string{"agent_message", "tool_call", "tool_call_update", "plan"} {
		sink.EXPECT().Emit(gomock.Any(), kind, gomock.Any()).Return(nil)
	}
	for _, u := range []acpsdk.SessionUpdate{
		acpsdk.UpdateAgentMessageText("hi"),
		{ToolCall: &acpsdk.SessionUpdateToolCall{Title: "t"}},
		{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "x"}},
		{Plan: &acpsdk.SessionUpdatePlan{}},
		{AgentThoughtChunk: &acpsdk.SessionUpdateAgentThoughtChunk{}},
	} {
		require.NoError(t, c.SessionUpdate(ctx, acpsdk.SessionNotification{Update: u}))
	}
	tests := []struct {
		name    string
		options []acpsdk.PermissionOption
		want    string
	}{
		{"always first", []acpsdk.PermissionOption{{OptionId: "o", Kind: acpsdk.PermissionOptionKindAllowOnce}, {OptionId: "a", Kind: acpsdk.PermissionOptionKindAllowAlways}}, "a"},
		{"once", []acpsdk.PermissionOption{{OptionId: "r", Kind: acpsdk.PermissionOptionKindRejectOnce}, {OptionId: "o", Kind: acpsdk.PermissionOptionKindAllowOnce}}, "o"},
		{"none", []acpsdk.PermissionOption{{OptionId: "r", Kind: acpsdk.PermissionOptionKindRejectOnce}}, ""},
	}
	for _, tt := range tests {
		sink.EXPECT().Emit(gomock.Any(), "permission", gomock.Any()).Return(context.Canceled)
		resp, err := c.RequestPermission(ctx, acpsdk.RequestPermissionRequest{Options: tt.options})
		require.NoError(t, err)
		if tt.want == "" {
			require.NotNil(t, resp.Outcome.Cancelled, tt.name)
			continue
		}
		require.Equal(t, tt.want, string(resp.Outcome.Selected.OptionId), tt.name)
	}
	c.setSink(nil)
	require.NoError(t, c.SessionUpdate(ctx, acpsdk.SessionNotification{Update: acpsdk.UpdateAgentMessageText("dropped")}))
	el, err := c.CreateElicitation(ctx, acpsdk.CreateElicitationRequest{})
	require.NoError(t, err)
	require.NotNil(t, el.Decline)
	require.NoError(t, c.CompleteElicitation(ctx, acpsdk.CompleteElicitationNotification{}))
}

// recordingSandbox runs commands on the host (as the host driver does)
// and keeps them.
type recordingSandbox struct {
	core.Sandbox
	mu   sync.Mutex
	runs []core.SandboxExec
}

func (r *recordingSandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	r.mu.Lock()
	r.runs = append(r.runs, spec)
	r.mu.Unlock()
	cmd := exec.CommandContext(ctx, spec.Args[0], spec.Args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = spec.Dir, spec.Stdout, spec.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go func() { _, _ = io.Copy(stdin, spec.Stdin) }()
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ctx.Err() == nil {
		return ee.ExitCode(), nil
	}
	return 0, err
}

func newSandbox(*testing.T) *recordingSandbox { return &recordingSandbox{} }

func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	sb := newSandbox(t)
	cwd := t.TempDir()
	r := NewRunner(map[string]RunnerConfig{
		"bad":   {Command: "/nonexistent"},
		"false": {Command: "bash", Args: []string{"-c", "echo broken >&2; exit 1"}, Env: map[string]string{"A": "1"}},
		"mute":  {Command: "sleep", Args: []string{"300"}},
	}, nil)
	_, err := r.Open(ctx, core.AgentSpec{Runner: "missing", Sandbox: sb, Cwd: cwd})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = r.Open(ctx, core.AgentSpec{Runner: "false", Cwd: cwd})
	require.ErrorContains(t, err, "no sandbox")
	_, err = r.Open(ctx, core.AgentSpec{Runner: "false", Sandbox: sb, Cwd: "rel"})
	require.ErrorContains(t, err, "not absolute")
	_, err = r.Open(ctx, core.AgentSpec{Runner: "bad", Sandbox: sb, Cwd: cwd})
	require.Error(t, err)

	_, err = r.Open(ctx, core.AgentSpec{Runner: "false", Sandbox: sb, Cwd: cwd, Env: map[string]string{"A": "grant", "B": "grant"}})
	require.ErrorContains(t, err, "acp initialize")
	require.ErrorContains(t, err, "broken")
	last := sb.runs[len(sb.runs)-1]
	require.Equal(t, []string{"bash", "-c", "echo broken >&2; exit 1"}, last.Args)
	require.Equal(t, cwd, last.Dir)
	require.Equal(t, map[string]string{"A": "1", "B": "grant"}, last.Env, "the runner's environment over the grant's")

	// an agent that never answers: Open gives up with ctx, and the
	// command is killed
	tctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = r.Open(tctx, core.AgentSpec{Runner: "mute", Sandbox: sb, Cwd: cwd})
	require.Error(t, err)
	require.Less(t, time.Since(start), 10*time.Second)
}
