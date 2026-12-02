// Package acp implements core.AgentRunner on the Agent Client Protocol
// (coder/acp-go-sdk): the agent is a stdio subprocess, the edge is the
// ACP client with file system and terminal access limited to the workspace.
package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"

	"orc/internal/core"
)

// RunnerConfig is one entry of runners in edge.yaml.
type RunnerConfig struct {
	Command string
	Args    []string
	Env     map[string]string
}

// Runner opens ACP sessions of configured agent commands.
type Runner struct {
	runners map[string]RunnerConfig
	logger  *slog.Logger
}

var _ core.AgentRunner = (*Runner)(nil)

// NewRunner returns a runner for the configured agents.
func NewRunner(runners map[string]RunnerConfig, logger *slog.Logger) *Runner {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Runner{runners: runners, logger: logger}
}

// Open starts the agent process, initializes ACP and opens a new session,
// loads spec.SessionID (which requires the loadSession capability) or
// forks spec.ForkFrom (which requires sessionCapabilities.fork).
func (r *Runner) Open(ctx context.Context, spec core.AgentSpec) (core.AgentSession, error) {
	cfg, ok := r.runners[spec.Runner]
	if !ok {
		return nil, fmt.Errorf("agent runner %q: %w", spec.Runner, core.ErrNotFound)
	}
	cwd, err := filepath.Abs(spec.Cwd)
	if err != nil {
		return nil, fmt.Errorf("cwd: %w", err)
	}
	cmd := exec.Command(cfg.Command, cfg.Args...) //nolint:gosec // configured agent command
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	for _, k := range sortedKeys(cfg.Env) {
		cmd.Env = append(cmd.Env, k+"="+cfg.Env[k])
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("agent stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("agent stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start agent %s: %w", cfg.Command, err)
	}
	s := &session{cmd: cmd, stderr: stderr, client: &client{cwd: cwd, logger: r.logger, terms: map[string]*terminal{}}}
	s.conn = acpsdk.NewClientSideConnection(s.client, stdin, stdout)
	s.conn.SetLogger(r.logger)
	if err := s.open(ctx, cwd, spec); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

type session struct {
	cmd     *exec.Cmd
	stderr  *lockedBuffer
	conn    *acpsdk.ClientSideConnection
	client  *client
	id      string
	cwd     string
	canFork bool
	once    sync.Once
}

func (s *session) open(ctx context.Context, cwd string, spec core.AgentSpec) error {
	init, err := s.conn.Initialize(ctx, acpsdk.InitializeRequest{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		ClientCapabilities: acpsdk.ClientCapabilities{
			Fs:       acpsdk.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
			Terminal: true,
		},
	})
	if err != nil {
		return fmt.Errorf("acp initialize: %w (stderr: %s)", err, strings.TrimSpace(s.stderr.String()))
	}
	servers := make([]acpsdk.McpServer, 0, len(spec.MCP))
	for _, m := range spec.MCP {
		env := make([]acpsdk.EnvVariable, 0, len(m.Env))
		for _, k := range sortedKeys(m.Env) {
			env = append(env, acpsdk.EnvVariable{Name: k, Value: m.Env[k]})
		}
		servers = append(servers, acpsdk.McpServer{Stdio: &acpsdk.McpServerStdio{Name: m.Name, Command: m.Command, Args: m.Args, Env: env}})
	}
	s.cwd = cwd
	s.canFork = init.AgentCapabilities.SessionCapabilities.Fork != nil
	if spec.ForkFrom != "" {
		if !s.canFork {
			return fmt.Errorf("agent cannot fork session %s: %w", spec.ForkFrom, core.ErrAffinityLost)
		}
		resp, err := s.conn.UnstableForkSession(ctx, acpsdk.UnstableForkSessionRequest{SessionId: acpsdk.SessionId(spec.ForkFrom), Cwd: cwd, McpServers: servers})
		if err != nil {
			return fmt.Errorf("acp session/fork %s: %w: %w", spec.ForkFrom, core.ErrAffinityLost, err)
		}
		s.id = string(resp.SessionId)
		return nil
	}
	if spec.SessionID != "" {
		if !init.AgentCapabilities.LoadSession {
			return fmt.Errorf("agent cannot load session %s: %w", spec.SessionID, core.ErrAffinityLost)
		}
		if _, err := s.conn.LoadSession(ctx, acpsdk.LoadSessionRequest{SessionId: acpsdk.SessionId(spec.SessionID), Cwd: cwd, McpServers: servers}); err != nil {
			return fmt.Errorf("acp session/load %s: %w: %w", spec.SessionID, core.ErrAffinityLost, err)
		}
		s.id = spec.SessionID
		return nil
	}
	resp, err := s.conn.NewSession(ctx, acpsdk.NewSessionRequest{Cwd: cwd, McpServers: servers})
	if err != nil {
		return fmt.Errorf("acp session/new: %w", err)
	}
	s.id = string(resp.SessionId)
	return nil
}

// ID returns the ACP session ID.
func (s *session) ID() string { return s.id }

// Prompt sends one prompt turn; session updates go to sink.
func (s *session) Prompt(ctx context.Context, text string, sink core.ProgressSink) error {
	s.client.setSink(sink)
	defer s.client.setSink(nil)
	if _, err := s.conn.Prompt(ctx, acpsdk.PromptRequest{SessionId: acpsdk.SessionId(s.id), Prompt: []acpsdk.ContentBlock{acpsdk.TextBlock(text)}}); err != nil {
		return fmt.Errorf("acp session/prompt: %w (stderr: %s)", err, strings.TrimSpace(s.stderr.String()))
	}
	return nil
}

// Snapshot forks the session without a prompt (session/fork, an unstable
// ACP method); "" when the agent does not offer it.
func (s *session) Snapshot(ctx context.Context) (string, error) {
	if !s.canFork {
		return "", nil
	}
	resp, err := s.conn.UnstableForkSession(ctx, acpsdk.UnstableForkSessionRequest{SessionId: acpsdk.SessionId(s.id), Cwd: s.cwd, McpServers: []acpsdk.McpServer{}})
	if err != nil {
		return "", fmt.Errorf("acp session/fork %s: %w", s.id, err)
	}
	return string(resp.SessionId), nil
}

// Close stops the agent process and its terminals.
func (s *session) Close() error {
	s.once.Do(func() {
		s.client.closeTerminals()
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		_ = s.cmd.Wait()
	})
	return nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// errOutsideWorkspace is returned for file and terminal access outside cwd.
var errOutsideWorkspace = errors.New("path outside the workspace")
