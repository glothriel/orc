package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"

	"orc/internal/core"
)

// client is the ACP client of one session. It offers the agent no file
// system and no terminal: the agent uses its own tools where it runs,
// inside its sandbox, which is the boundary (a client terminal would run
// the agent's commands on the worker).
type client struct {
	logger *slog.Logger
	mu     sync.Mutex
	sink   core.ProgressSink
}

var _ acpsdk.Client = (*client)(nil)

func (c *client) setSink(s core.ProgressSink) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sink = s
}

func (c *client) emit(ctx context.Context, kind string, data any) {
	c.mu.Lock()
	sink := c.sink
	c.mu.Unlock()
	if sink == nil {
		return
	}
	if err := sink.Emit(ctx, kind, data); err != nil {
		c.logger.Warn("progress event", "kind", kind, "error", err)
	}
}

// SessionUpdate forwards agent messages, tool calls and plans as job events.
func (c *client) SessionUpdate(ctx context.Context, n acpsdk.SessionNotification) error {
	u := n.Update
	var kind string
	switch {
	case u.AgentMessageChunk != nil:
		kind = "agent_message"
	case u.ToolCall != nil:
		kind = "tool_call"
	case u.ToolCallUpdate != nil:
		kind = "tool_call_update"
	case u.Plan != nil:
		kind = "plan"
	default:
		return nil
	}
	b, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("session update: %w", err)
	}
	var data any
	if err := json.Unmarshal(b, &data); err != nil {
		return fmt.Errorf("session update: %w", err)
	}
	c.emit(ctx, kind, data)
	return nil
}

// RequestPermission allows automatically: allow_always, else allow_once.
func (c *client) RequestPermission(ctx context.Context, p acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	chosen := ""
	for _, kind := range []acpsdk.PermissionOptionKind{acpsdk.PermissionOptionKindAllowAlways, acpsdk.PermissionOptionKindAllowOnce} {
		for _, o := range p.Options {
			if o.Kind == kind && chosen == "" {
				chosen = string(o.OptionId)
			}
		}
	}
	title, _ := p.ToolCall.Title.Value()
	c.emit(ctx, "permission", map[string]any{"tool": title, "option": chosen})
	if chosen == "" {
		return acpsdk.RequestPermissionResponse{Outcome: acpsdk.RequestPermissionOutcome{Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{}}}, nil
	}
	return acpsdk.RequestPermissionResponse{Outcome: acpsdk.RequestPermissionOutcome{Selected: &acpsdk.RequestPermissionOutcomeSelected{OptionId: acpsdk.PermissionOptionId(chosen)}}}, nil
}

// CreateElicitation declines: nobody answers questions in v1.
func (c *client) CreateElicitation(context.Context, acpsdk.CreateElicitationRequest) (acpsdk.CreateElicitationResponse, error) {
	return acpsdk.CreateElicitationResponse{Decline: &acpsdk.CreateElicitationDecline{Action: "decline"}}, nil
}

// CompleteElicitation is ignored.
func (c *client) CompleteElicitation(context.Context, acpsdk.CompleteElicitationNotification) error {
	return nil
}

// The file system and terminal methods are not offered (no client
// capabilities): an agent that calls them anyway gets method not found.

// ReadTextFile is not offered.
func (c *client) ReadTextFile(context.Context, acpsdk.ReadTextFileRequest) (acpsdk.ReadTextFileResponse, error) {
	return acpsdk.ReadTextFileResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodFsReadTextFile)
}

// WriteTextFile is not offered.
func (c *client) WriteTextFile(context.Context, acpsdk.WriteTextFileRequest) (acpsdk.WriteTextFileResponse, error) {
	return acpsdk.WriteTextFileResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodFsWriteTextFile)
}

// CreateTerminal is not offered.
func (c *client) CreateTerminal(context.Context, acpsdk.CreateTerminalRequest) (acpsdk.CreateTerminalResponse, error) {
	return acpsdk.CreateTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalCreate)
}

// TerminalOutput is not offered.
func (c *client) TerminalOutput(context.Context, acpsdk.TerminalOutputRequest) (acpsdk.TerminalOutputResponse, error) {
	return acpsdk.TerminalOutputResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalOutput)
}

// WaitForTerminalExit is not offered.
func (c *client) WaitForTerminalExit(context.Context, acpsdk.WaitForTerminalExitRequest) (acpsdk.WaitForTerminalExitResponse, error) {
	return acpsdk.WaitForTerminalExitResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalWaitForExit)
}

// KillTerminal is not offered.
func (c *client) KillTerminal(context.Context, acpsdk.KillTerminalRequest) (acpsdk.KillTerminalResponse, error) {
	return acpsdk.KillTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalKill)
}

// ReleaseTerminal is not offered.
func (c *client) ReleaseTerminal(context.Context, acpsdk.ReleaseTerminalRequest) (acpsdk.ReleaseTerminalResponse, error) {
	return acpsdk.ReleaseTerminalResponse{}, acpsdk.NewMethodNotFound(acpsdk.ClientMethodTerminalRelease)
}
