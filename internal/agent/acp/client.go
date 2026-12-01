package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"

	"orc/internal/core"
)

// client is the ACP client of one session.
type client struct {
	cwd    string
	logger *slog.Logger
	mu     sync.Mutex
	sink   core.ProgressSink
	terms  map[string]*terminal
	nextID int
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

// inside resolves p and checks it is inside the workspace.
func (c *client) inside(p string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.cwd, p)
	}
	p = filepath.Clean(p)
	if p != c.cwd && !strings.HasPrefix(p, c.cwd+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: %w", p, errOutsideWorkspace)
	}
	return p, nil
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

// ReadTextFile reads a file inside the workspace.
func (c *client) ReadTextFile(_ context.Context, p acpsdk.ReadTextFileRequest) (acpsdk.ReadTextFileResponse, error) {
	path, err := c.inside(p.Path)
	if err != nil {
		return acpsdk.ReadTextFileResponse{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return acpsdk.ReadTextFileResponse{}, fmt.Errorf("read %s: %w", p.Path, err)
	}
	content := string(b)
	if p.Line != nil || p.Limit != nil {
		lines := strings.Split(content, "\n")
		start := 0
		if p.Line != nil && *p.Line > 0 {
			start = int(min(*p.Line-1, int64(len(lines))))
		}
		end := len(lines)
		if p.Limit != nil && *p.Limit > 0 {
			end = start + int(min(*p.Limit, int64(end-start)))
		}
		content = strings.Join(lines[start:end], "\n")
	}
	return acpsdk.ReadTextFileResponse{Content: content}, nil
}

// WriteTextFile writes a file inside the workspace.
func (c *client) WriteTextFile(_ context.Context, p acpsdk.WriteTextFileRequest) (acpsdk.WriteTextFileResponse, error) {
	path, err := c.inside(p.Path)
	if err != nil {
		return acpsdk.WriteTextFileResponse{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return acpsdk.WriteTextFileResponse{}, fmt.Errorf("write %s: %w", p.Path, err)
	}
	if err := os.WriteFile(path, []byte(p.Content), 0o644); err != nil { //nolint:gosec // workspace files
		return acpsdk.WriteTextFileResponse{}, fmt.Errorf("write %s: %w", p.Path, err)
	}
	return acpsdk.WriteTextFileResponse{}, nil
}

// CreateElicitation declines: nobody answers questions in v1.
func (c *client) CreateElicitation(context.Context, acpsdk.CreateElicitationRequest) (acpsdk.CreateElicitationResponse, error) {
	return acpsdk.CreateElicitationResponse{Decline: &acpsdk.CreateElicitationDecline{Action: "decline"}}, nil
}

// CompleteElicitation is ignored.
func (c *client) CompleteElicitation(context.Context, acpsdk.CompleteElicitationNotification) error {
	return nil
}

// terminal is a process started by the agent.
type terminal struct {
	cmd   *exec.Cmd
	out   *lockedBuffer
	limit int64
	done  chan struct{}
	code  int64
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("terminal output: %w", err)
	}
	return n, nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// CreateTerminal starts a command inside the workspace.
func (c *client) CreateTerminal(_ context.Context, p acpsdk.CreateTerminalRequest) (acpsdk.CreateTerminalResponse, error) {
	dir := c.cwd
	if p.Cwd != nil {
		d, err := c.inside(*p.Cwd)
		if err != nil {
			return acpsdk.CreateTerminalResponse{}, err
		}
		dir = d
	}
	cmd := exec.Command(p.Command, p.Args...) //nolint:gosec // the agent's own command, confined to the workspace
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for _, e := range p.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	t := &terminal{cmd: cmd, out: &lockedBuffer{}, done: make(chan struct{})}
	if p.OutputByteLimit != nil {
		t.limit = *p.OutputByteLimit
	}
	cmd.Stdout, cmd.Stderr = t.out, t.out
	if err := cmd.Start(); err != nil {
		return acpsdk.CreateTerminalResponse{}, fmt.Errorf("terminal: %w", err)
	}
	go func() {
		_ = cmd.Wait()
		t.code = int64(cmd.ProcessState.ExitCode())
		close(t.done)
	}()
	c.mu.Lock()
	c.nextID++
	id := fmt.Sprintf("term-%d", c.nextID)
	c.terms[id] = t
	c.mu.Unlock()
	c.emit(context.Background(), "tool_call", map[string]any{"terminal": id, "command": p.Command, "args": p.Args})
	return acpsdk.CreateTerminalResponse{TerminalId: acpsdk.TerminalId(id)}, nil
}

func (c *client) term(id string) (*terminal, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.terms[id]
	if !ok {
		return nil, fmt.Errorf("terminal %s: %w", id, core.ErrNotFound)
	}
	return t, nil
}

// TerminalOutput returns the output so far.
func (c *client) TerminalOutput(_ context.Context, p acpsdk.TerminalOutputRequest) (acpsdk.TerminalOutputResponse, error) {
	t, err := c.term(string(p.TerminalId))
	if err != nil {
		return acpsdk.TerminalOutputResponse{}, err
	}
	out, truncated := t.out.String(), false
	if t.limit > 0 && int64(len(out)) > t.limit {
		out, truncated = out[int64(len(out))-t.limit:], true
	}
	resp := acpsdk.TerminalOutputResponse{Output: out, Truncated: truncated}
	select {
	case <-t.done:
		code := t.code
		resp.ExitStatus = &acpsdk.TerminalExitStatus{ExitCode: &code}
	default:
	}
	return resp, nil
}

// WaitForTerminalExit waits for the command to exit.
func (c *client) WaitForTerminalExit(ctx context.Context, p acpsdk.WaitForTerminalExitRequest) (acpsdk.WaitForTerminalExitResponse, error) {
	t, err := c.term(string(p.TerminalId))
	if err != nil {
		return acpsdk.WaitForTerminalExitResponse{}, err
	}
	select {
	case <-t.done:
	case <-ctx.Done():
		return acpsdk.WaitForTerminalExitResponse{}, fmt.Errorf("wait terminal: %w", ctx.Err())
	}
	code := t.code
	return acpsdk.WaitForTerminalExitResponse{ExitCode: &code}, nil
}

// KillTerminal kills the command.
func (c *client) KillTerminal(_ context.Context, p acpsdk.KillTerminalRequest) (acpsdk.KillTerminalResponse, error) {
	t, err := c.term(string(p.TerminalId))
	if err != nil {
		return acpsdk.KillTerminalResponse{}, err
	}
	_ = t.cmd.Process.Kill()
	return acpsdk.KillTerminalResponse{}, nil
}

// ReleaseTerminal kills the command and forgets it.
func (c *client) ReleaseTerminal(ctx context.Context, p acpsdk.ReleaseTerminalRequest) (acpsdk.ReleaseTerminalResponse, error) {
	if _, err := c.KillTerminal(ctx, acpsdk.KillTerminalRequest{SessionId: p.SessionId, TerminalId: p.TerminalId}); err != nil {
		return acpsdk.ReleaseTerminalResponse{}, err
	}
	c.mu.Lock()
	delete(c.terms, string(p.TerminalId))
	c.mu.Unlock()
	return acpsdk.ReleaseTerminalResponse{}, nil
}

func (c *client) closeTerminals() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, t := range c.terms {
		_ = t.cmd.Process.Kill()
		delete(c.terms, id)
	}
}
