package nodes

import (
	"context"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// Check runs a manifest command list or a command on the edge.
type Check struct{}

// NewCheck returns the check node type.
func NewCheck() Check { return Check{} }

// Ports returns pass, fail and failed.
func (Check) Ports(core.NodeSpec) []string { return []string{"pass", "fail", PortFailed} }

// Validate checks run xor cmd and timeout.
func (Check) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{
		{name: "run", kind: kindString},
		{name: "cmd", kind: kindString},
		{name: "timeout", kind: kindDuration},
		{name: "env", kind: kindMap},
	})
	probs = append(probs, checkEnv(spec)...)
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

// DefaultCheckTimeout is the check timeout when none is set.
const DefaultCheckTimeout = 30 * time.Minute

// Execute runs the check job on an edge.
func (Check) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	timeout := DefaultCheckTimeout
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
	return runEdgeJob(ctx, x, spec, "check", params, "pass", "fail")
}
