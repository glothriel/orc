package handlers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// WorkspaceEnv names the variable holding the workspace root for commands
// and agents.
const WorkspaceEnv = "ORC_WORKSPACE"

// agentEnv is the grant env plus the workspace root.
func agentEnv(grant core.SandboxGrant, ws core.WorkspaceDir) map[string]string {
	env := make(map[string]string, len(grant.Env)+1)
	for k, v := range grant.Env {
		env[k] = v
	}
	env[WorkspaceEnv] = ws.Root
	return env
}

// MaxOutput is the maximum length of the shell output kept in the result.
const MaxOutput = 20000

// Shell runs manifest commands (run) or one command (cmd) in the worktree.
type Shell struct {
	sandboxes core.WorkflowRunSandboxes
	base      Base
}

// NewShell returns the shell handler; the commands run in the workflow run's
// sandbox.
func NewShell(sandboxes core.WorkflowRunSandboxes, base Base) *Shell {
	return &Shell{sandboxes: sandboxes, base: base}
}

type shellParams struct {
	Run      string  `json:"run"`
	Cmd      string  `json:"cmd"`
	TimeoutS float64 `json:"timeout_s"`
	// Env is added to the environment of every command; ORC_WORKSPACE wins.
	Env map[string]string `json:"env"`
	// Egress is the proxies the job may reach, with settings
	Egress map[string]map[string]any `json:"egress"`
}

// commandEnv lists the node's env sorted by name, then ORC_WORKSPACE last.
func commandEnv(env map[string]string, ws core.WorkspaceDir) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		if k != WorkspaceEnv {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return append(out, WorkspaceEnv+"="+ws.Root)
}

// Egress is the proxies the job's grant holds.
func (c *Shell) Egress(job core.Job) (map[string]map[string]any, error) {
	p, err := params[shellParams](job)
	if err != nil {
		return nil, err
	}
	return p.Egress, nil
}

// Handle runs the commands until the first failure.
func (c *Shell) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, sink core.ProgressSink) (core.JobResult, error) {
	p, err := params[shellParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	repo, err := ws.Target()
	if err != nil {
		return core.JobResult{}, err
	}
	var cmds []string
	switch {
	case p.Cmd != "":
		cmds = []string{p.Cmd}
	case p.Run == "validate":
		cmds = repo.Manifest.Validate
	case p.Run == "setup":
		cmds = repo.Manifest.Setup
	default:
		return core.JobResult{}, fmt.Errorf("shell: unknown run %q", p.Run)
	}
	exec, done, err := jobExec(ctx, c.sandboxes, c.base, job, ws, false, p.Egress)
	if err != nil {
		return core.JobResult{}, err
	}
	defer done()
	emitGrant(ctx, sink, p.Egress, nil)
	if p.TimeoutS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(p.TimeoutS*float64(time.Second)))
		defer cancel()
	}
	var out strings.Builder
	code := 0
	for _, cmd := range cmds {
		fmt.Fprintf(&out, "$ %s\n", cmd)
		res, err := exec.Run(ctx, core.ExecSpec{Command: cmd, Shell: true, Dir: repo.Path, Env: commandEnv(p.Env, ws)})
		out.WriteString(res.Stdout + res.Stderr)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fmt.Fprintf(&out, "\ntimeout after %gs\n", p.TimeoutS)
			code = -1
			break
		}
		if err != nil {
			return core.JobResult{}, fmt.Errorf("shell %q: %w", cmd, err)
		}
		if res.ExitCode != 0 {
			code = res.ExitCode
			break
		}
	}
	text := tail(out.String(), MaxOutput)
	_ = sink.Emit(ctx, "shell_output", map[string]any{"output": text, "exit_code": code})
	output := map[string]any{"exit_code": code, "output": text}
	if code != 0 {
		return core.JobResult{Status: core.JobFailed, Port: "fail", Output: output}, nil
	}
	return core.JobResult{Status: core.JobOK, Port: "pass", Output: output}, nil
}

// tail keeps the last n bytes of s (the end of a log matters most).
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
