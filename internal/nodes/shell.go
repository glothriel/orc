package nodes

import (
	"context"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// Shell runs a manifest command list or a command on the worker.
type Shell struct{}

// NewShell returns the shell node type.
func NewShell() Shell { return Shell{} }

func shellDef() core.NodeDef {
	return core.NodeDef{
		Type:    "shell",
		Summary: "Runs the manifest's `validate` or `setup` commands, or one command, in the workspace on a worker. The first non-zero exit stops the run.",
		Where:   whereWorker,
		Keys: []core.Key{
			{Name: "run", Kind: core.KindString, Templated: true, Meaning: "`validate` or `setup`: which command list of the repository's manifest to run; exactly one of `run` and `cmd` is required"},
			{Name: "cmd", Kind: core.KindString, Templated: true, Meaning: "one shell command; exactly one of `run` and `cmd` is required"},
			{Name: "timeout", Kind: core.KindDuration, Default: "30m", Meaning: "the whole run, all commands together"},
			{Name: "concurrency_pool", Kind: core.KindString, Default: "heavy", Meaning: "the concurrency pool of the worker whose limit the job counts against; a name matching `^[a-z][a-z0-9_]{0,30}$` that the worker lists under `concurrency_pools`"},
			{Name: "env", Kind: core.KindMap, Templated: true, Meaning: "environment variables, name to string, added to every command; names starting with `ORC_` are rejected"},
		},
		Ports: []core.Port{
			{Name: "pass", When: "all commands exited 0"},
			{Name: "fail", When: "a command failed or timed out"},
			{Name: PortFailed, When: "the job could not run"},
		},
		Outputs: []core.Field{
			{Name: "exit_code", Type: "number", Meaning: "the exit code, -1 on timeout"},
			{Name: "output", Type: "string", Meaning: "the commands and their combined stdout and stderr, the last 20000 bytes"},
			{Name: "error", Type: "string", Meaning: "why the job failed, when it did"},
		},
		Prose: func() string { return shellProse },
	}
}

// Definition returns the definition of the shell node type.
func (Shell) Definition() core.NodeDef { return shellDef() }

// Ports returns the declared ports.
func (Shell) Ports(core.NodeSpec) []string { return portNames(shellDef()) }

// Validate checks run xor cmd and timeout.
func (Shell) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, shellDef().Keys)
	probs = append(probs, checkEnv(spec)...)
	probs = append(probs, checkPool(spec)...)
	_, hasRun := spec.Attrs["run"]
	_, hasCmd := spec.Attrs["cmd"]
	if hasRun == hasCmd {
		probs = append(probs, problem(spec, "", "exactly one of run and cmd is required"))
	}
	if run, ok := spec.Attrs["run"].(string); ok && run != "validate" && run != "setup" {
		probs = append(probs, problem(spec, "run", "run must be validate or setup, got %q", run))
	}
	return probs
}

// checkEnv reports env values that are not strings and names starting with ORC_.
func checkEnv(spec core.NodeSpec) []core.Problem {
	env, ok := spec.Attrs["env"].(map[string]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	var probs []core.Problem
	for _, k := range names {
		if strings.HasPrefix(k, "ORC_") {
			probs = append(probs, problem(spec, "env", "env name %q is reserved: names starting with ORC_ are not allowed", k))
		}
		if _, ok := env[k].(string); !ok {
			probs = append(probs, problem(spec, "env", "env value of %q must be a string", k))
		}
	}
	return probs
}

// DefaultShellTimeout is the shell timeout when none is set.
const DefaultShellTimeout = 30 * time.Minute

// Execute runs the shell job on a worker.
func (Shell) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	timeout := DefaultShellTimeout
	if t, ok := spec.Attrs["timeout"].(string); ok {
		d, err := parseDuration(t)
		if err != nil {
			return core.Outcome{}, err
		}
		timeout = d
	}
	params := map[string]any{"timeout_s": timeout.Seconds()}
	if run, ok := spec.Attrs["run"]; ok {
		params["run"] = run
	}
	if cmd, ok := spec.Attrs["cmd"]; ok {
		params["cmd"] = cmd
	}
	if env, ok := spec.Attrs["env"]; ok {
		params["env"] = env
	}
	return runWorkerJob(ctx, x, spec, "shell", poolOf(spec), params, "pass", "fail")
}
