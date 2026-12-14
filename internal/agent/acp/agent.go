// Package acp implements core.Agents on the Agent Client Protocol
// (coder/acp-go-sdk): the agent is a command in a sandbox speaking ACP on
// its stdin and stdout; the worker is the ACP client, which offers it no
// file system and no terminal (the agent's own tools work inside the
// sandbox).
package acp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	acpsdk "github.com/coder/acp-go-sdk"

	"orc/internal/core"
)

// AgentConfig is one entry of agents in worker.yaml.
type AgentConfig struct {
	Command string
	Args    []string
	Env     map[string]string
}

// Agent opens ACP sessions of configured agent commands.
type Agent struct {
	agents map[string]AgentConfig
	limits map[string]LimitClassifier
	logger *slog.Logger
}

var _ core.Agents = (*Agent)(nil)

// NewAgent returns an Agent for the configured agents.
func NewAgent(agents map[string]AgentConfig, logger *slog.Logger) *Agent {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Agent{agents: agents, limits: builtinLimitClassifiers(), logger: logger}
}

// Open starts the agent in spec.Sandbox, initializes ACP over the
// command's stdin and stdout and opens a new session, loads
// spec.SessionID (which requires the loadSession capability) or forks
// spec.ForkFrom (which requires sessionCapabilities.fork).
func (r *Agent) Open(ctx context.Context, spec core.AgentSpec) (core.AgentSession, error) {
	cfg, ok := r.agents[spec.Agent]
	if !ok {
		return nil, fmt.Errorf("agent %q: %w", spec.Agent, core.ErrNotFound)
	}
	if spec.Sandbox == nil {
		return nil, errors.New("agent: no sandbox")
	}
	if !path.IsAbs(spec.Cwd) {
		return nil, fmt.Errorf("agent: cwd %q is not absolute", spec.Cwd)
	}
	// the agent's own environment over the sandbox grant's
	env := maps.Clone(spec.Env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, cfg.Env)
	// the agent lives until Close, not until ctx ends
	procCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	s := &session{cancel: cancel, stdin: stdinW, exited: make(chan struct{}), stderr: &lockedBuffer{}, client: &client{logger: r.logger}, limit: r.limits[spec.Agent]}
	go func() {
		defer close(s.exited)
		code, err := spec.Sandbox.Exec(procCtx, core.SandboxExec{
			Args: append([]string{cfg.Command}, cfg.Args...), Env: env, Dir: spec.Cwd,
			Stdin: stdinR, Stdout: stdoutW, Stderr: s.stderr,
		})
		if err == nil {
			err = fmt.Errorf("%w (exit code %d)", errExited, code)
		}
		// the connection sees the end of the agent's output, and writes to
		// it fail
		_ = stdoutW.Close()
		_ = stdinR.CloseWithError(err)
	}()
	s.conn = acpsdk.NewClientSideConnection(s.client, stdinW, stdoutR)
	s.conn.SetLogger(r.logger)
	if err := s.open(ctx, spec.Cwd, spec); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// errNoHTTPMCP: the agent cannot reach the worker's MCP server.
var errNoHTTPMCP = errors.New("the agent does not support MCP servers over HTTP (mcpCapabilities.http), which orc's tools need")

// errExited is the end of an agent process.
var errExited = errors.New("the agent exited")

type session struct {
	cancel  context.CancelFunc
	stdin   *io.PipeWriter
	exited  chan struct{}
	stderr  *lockedBuffer
	conn    *acpsdk.ClientSideConnection
	client  *client
	id      string
	cwd     string
	canFork bool
	limit   LimitClassifier // nil: the agent's limits are not classified
	once    sync.Once
}

func (s *session) open(ctx context.Context, cwd string, spec core.AgentSpec) error {
	// no client file system or terminal: the agent works with its own
	// tools inside the sandbox
	init, err := s.conn.Initialize(ctx, acpsdk.InitializeRequest{ProtocolVersion: acpsdk.ProtocolVersionNumber})
	if err != nil {
		return fmt.Errorf("acp initialize: %w (stderr: %s)", err, strings.TrimSpace(s.stderr.String()))
	}
	if len(spec.MCP) > 0 && !init.AgentCapabilities.McpCapabilities.Http {
		return errNoHTTPMCP
	}
	// sent again on load and fork: the agent keeps no MCP servers of
	// earlier connections
	servers := make([]acpsdk.McpServer, 0, len(spec.MCP))
	for _, m := range spec.MCP {
		headers := make([]acpsdk.HttpHeader, 0, len(m.Headers))
		for _, k := range sortedKeys(m.Headers) {
			headers = append(headers, acpsdk.HttpHeader{Name: k, Value: m.Headers[k]})
		}
		servers = append(servers, acpsdk.McpServer{Http: &acpsdk.McpServerHttpInline{Name: m.Name, Url: m.URL, Headers: headers}})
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
		return s.setModel(ctx, spec, resp.ConfigOptions)
	}
	if spec.SessionID != "" {
		if !init.AgentCapabilities.LoadSession {
			return fmt.Errorf("agent cannot load session %s: %w", spec.SessionID, core.ErrAffinityLost)
		}
		resp, err := s.conn.LoadSession(ctx, acpsdk.LoadSessionRequest{SessionId: acpsdk.SessionId(spec.SessionID), Cwd: cwd, McpServers: servers})
		if err != nil {
			return fmt.Errorf("acp session/load %s: %w: %w", spec.SessionID, core.ErrAffinityLost, err)
		}
		s.id = spec.SessionID
		return s.setModel(ctx, spec, resp.ConfigOptions)
	}
	resp, err := s.conn.NewSession(ctx, acpsdk.NewSessionRequest{Cwd: cwd, McpServers: servers})
	if err != nil {
		return fmt.Errorf("acp session/new: %w", err)
	}
	s.id = string(resp.SessionId)
	return s.setModel(ctx, spec, resp.ConfigOptions)
}

// setModel sets spec.Model through the session config option of category
// model, which must offer it. It does nothing without a model.
func (s *session) setModel(ctx context.Context, spec core.AgentSpec, options []acpsdk.SessionConfigOption) error {
	if spec.Model == "" {
		return nil
	}
	var choices []string
	var optionID acpsdk.SessionConfigId
	found := false
	for _, o := range options {
		sel := o.Select
		if sel == nil || sel.Category == nil || *sel.Category != acpsdk.SessionConfigOptionCategoryModel {
			continue
		}
		optionID, found = sel.Id, true
		var all []acpsdk.SessionConfigSelectOption
		if sel.Options.Ungrouped != nil {
			all = append(all, *sel.Options.Ungrouped...)
		}
		if sel.Options.Grouped != nil {
			for _, g := range *sel.Options.Grouped {
				all = append(all, g.Options...)
			}
		}
		for _, c := range all {
			choices = append(choices, string(c.Value))
		}
		break
	}
	if !found {
		return fmt.Errorf("agent %q: cannot set model %q: the agent offers no config option of category model", spec.Agent, spec.Model)
	}
	if !slices.Contains(choices, spec.Model) {
		return fmt.Errorf("agent %q: model %q is not one of its choices: %s", spec.Agent, spec.Model, strings.Join(choices, ", "))
	}
	_, err := s.conn.SetSessionConfigOption(ctx, acpsdk.SetSessionConfigOptionRequest{ValueId: &acpsdk.SetSessionConfigOptionValueId{
		SessionId: acpsdk.SessionId(s.id), ConfigId: optionID, Value: acpsdk.SessionConfigValueId(spec.Model),
	}})
	if err != nil {
		return fmt.Errorf("agent %q: acp session/set_config_option model %q: %w", spec.Agent, spec.Model, err)
	}
	return nil
}

// ID returns the ACP session ID.
func (s *session) ID() string { return s.id }

// Prompt sends one prompt turn; session updates go to sink.
func (s *session) Prompt(ctx context.Context, text string, sink core.ProgressSink) error {
	s.client.setSink(sink)
	defer s.client.setSink(nil)
	if _, err := s.conn.Prompt(ctx, acpsdk.PromptRequest{SessionId: acpsdk.SessionId(s.id), Prompt: []acpsdk.ContentBlock{acpsdk.TextBlock(text)}}); err != nil {
		if s.limit != nil {
			if rl := s.limit.ClassifyLimit(err); rl != nil {
				rl.Err = err
				err = rl
			}
		}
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

// Close stops the agent (its command in the sandbox, killed with what it
// started) and waits for it.
func (s *session) Close() error {
	s.once.Do(func() {
		_ = s.stdin.Close()
		s.cancel()
		<-s.exited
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

// lockedBuffer keeps the agent's stderr for error messages.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("agent stderr: %w", err)
	}
	return n, nil
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
