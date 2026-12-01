//go:build integration

package acp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
)

func newClient(t *testing.T) (*client, *mocks.MockProgressSink) {
	t.Helper()
	sink := mocks.NewMockProgressSink(gomock.NewController(t))
	c := &client{cwd: t.TempDir(), logger: slog.New(slog.DiscardHandler), terms: map[string]*terminal{}}
	c.setSink(sink)
	return c, sink
}

func TestFiles(t *testing.T) {
	ctx := context.Background()
	c, _ := newClient(t)
	_, err := c.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{Path: "sub/a.txt", Content: "1\n2\n3\n4"})
	require.NoError(t, err)
	res, err := c.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{Path: filepath.Join(c.cwd, "sub/a.txt")})
	require.NoError(t, err)
	require.Equal(t, "1\n2\n3\n4", res.Content)
	line, limit := int64(2), int64(2)
	res, err = c.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{Path: "sub/a.txt", Line: &line, Limit: &limit})
	require.NoError(t, err)
	require.Equal(t, "2\n3", res.Content)

	_, err = c.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{Path: "../escape.txt", Content: "x"})
	require.ErrorIs(t, err, errOutsideWorkspace)
	_, err = c.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{Path: "/etc/passwd"})
	require.ErrorIs(t, err, errOutsideWorkspace)
	_, err = c.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{Path: "missing.txt"})
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(c.cwd, "ro"), nil, 0o400))
	_, err = c.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{Path: "ro/x", Content: "x"})
	require.Error(t, err)
}

func TestTerminal(t *testing.T) {
	ctx := context.Background()
	c, sink := newClient(t)
	sink.EXPECT().Emit(gomock.Any(), "tool_call", gomock.Any()).Return(nil).Times(2)
	limit := int64(3)
	sub := "."
	created, err := c.CreateTerminal(ctx, acpsdk.CreateTerminalRequest{Command: "bash", Args: []string{"-c", "echo hello; exit 4"}, Cwd: &sub,
		Env: []acpsdk.EnvVariable{{Name: "X", Value: "1"}}, OutputByteLimit: &limit})
	require.NoError(t, err)
	exit, err := c.WaitForTerminalExit(ctx, acpsdk.WaitForTerminalExitRequest{TerminalId: created.TerminalId})
	require.NoError(t, err)
	require.Equal(t, int64(4), *exit.ExitCode)
	out, err := c.TerminalOutput(ctx, acpsdk.TerminalOutputRequest{TerminalId: created.TerminalId})
	require.NoError(t, err)
	require.Equal(t, "lo\n", out.Output)
	require.True(t, out.Truncated)
	require.Equal(t, int64(4), *out.ExitStatus.ExitCode)
	_, err = c.ReleaseTerminal(ctx, acpsdk.ReleaseTerminalRequest{TerminalId: created.TerminalId})
	require.NoError(t, err)
	_, err = c.TerminalOutput(ctx, acpsdk.TerminalOutputRequest{TerminalId: created.TerminalId})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = c.WaitForTerminalExit(ctx, acpsdk.WaitForTerminalExitRequest{TerminalId: "nope"})
	require.Error(t, err)
	_, err = c.KillTerminal(ctx, acpsdk.KillTerminalRequest{TerminalId: "nope"})
	require.Error(t, err)
	_, err = c.ReleaseTerminal(ctx, acpsdk.ReleaseTerminalRequest{TerminalId: "nope"})
	require.Error(t, err)

	outside := "/"
	_, err = c.CreateTerminal(ctx, acpsdk.CreateTerminalRequest{Command: "true", Cwd: &outside})
	require.ErrorIs(t, err, errOutsideWorkspace)
	_, err = c.CreateTerminal(ctx, acpsdk.CreateTerminalRequest{Command: "/nonexistent"})
	require.Error(t, err)

	running, err := c.CreateTerminal(ctx, acpsdk.CreateTerminalRequest{Command: "sleep", Args: []string{"30"}})
	require.NoError(t, err)
	out, err = c.TerminalOutput(ctx, acpsdk.TerminalOutputRequest{TerminalId: running.TerminalId})
	require.NoError(t, err)
	require.Nil(t, out.ExitStatus)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = c.WaitForTerminalExit(cctx, acpsdk.WaitForTerminalExitRequest{TerminalId: running.TerminalId})
	require.Error(t, err)
	c.closeTerminals()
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

func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	r := NewRunner(map[string]RunnerConfig{"bad": {Command: "/nonexistent"}, "false": {Command: "false"}}, nil)
	_, err := r.Open(ctx, core.AgentSpec{Runner: "missing", Cwd: t.TempDir()})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = r.Open(ctx, core.AgentSpec{Runner: "bad", Cwd: t.TempDir()})
	require.Error(t, err)
	_, err = r.Open(ctx, core.AgentSpec{Runner: "false", Cwd: t.TempDir()})
	require.ErrorContains(t, err, "acp initialize")
}
