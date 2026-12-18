package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"orc/internal/core"
)

// PluginSetup is what a plugin runs in a sandbox at every grant. It has the
// shape of plugin.PluginSetup, which internal/worker must not import.
type PluginSetup struct {
	// Plugin is the plugin's name; plugin setups run in its alphabetical order.
	Plugin string
	// Proxies are the full names of the plugin's proxies; with none of them
	// granted the plugin setup does not run.
	Proxies []string
	// Run returns the shell commands for the plugin's own granted proxies
	// (name to settings).
	Run func(granted map[string]map[string]any) ([]string, error)
}

// DefaultPluginSetupTimeout bounds the commands of one plugin per grant.
const DefaultPluginSetupTimeout = 2 * time.Minute

// PluginSetupOutputLimit is the most output bytes of a plugin setup that are
// reported or put in an error: its tail.
const PluginSetupOutputLimit = 8 << 10

func outputTail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > PluginSetupOutputLimit {
		s = "..." + s[len(s)-PluginSetupOutputLimit:]
	}
	return s
}

// runPluginSetups runs the plugin setups of the plugins granted a proxy by
// access with exec (which carries the grant's environment). Commands run
// through "bash -lc"; the first failure stops the plugin setup and the later
// plugins. Output goes to the report of ctx, not the commands or the env.
func runPluginSetups(ctx context.Context, exec core.Exec, setups []PluginSetup, timeout time.Duration, access core.SandboxAccess) error {
	if timeout <= 0 {
		timeout = DefaultPluginSetupTimeout
	}
	sorted := slices.Clone(setups)
	slices.SortStableFunc(sorted, func(a, b PluginSetup) int { return strings.Compare(a.Plugin, b.Plugin) })
	for _, ps := range sorted {
		granted := map[string]map[string]any{}
		for _, name := range ps.Proxies {
			if settings, ok := access.Egress[name]; ok {
				if settings == nil {
					settings = map[string]any{}
				}
				granted[name] = settings
			}
		}
		if len(granted) == 0 || ps.Run == nil {
			continue
		}
		if err := runPluginSetup(ctx, exec, ps, granted, timeout); err != nil {
			return err
		}
	}
	return nil
}

func runPluginSetup(ctx context.Context, exec core.Exec, ps PluginSetup, granted map[string]map[string]any, timeout time.Duration) error {
	cmds, err := ps.Run(granted)
	if err != nil {
		return fmt.Errorf("plugin setup of %s: %w", ps.Plugin, err)
	}
	if len(cmds) == 0 {
		return nil
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out strings.Builder
	code := 0
	var failure error
	for _, cmd := range cmds {
		res, err := exec.Run(ctx, core.ExecSpec{Command: cmd, Shell: true})
		out.WriteString(res.Stdout)
		out.WriteString(res.Stderr)
		if err != nil {
			code = -1
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				failure = fmt.Errorf("timed out after %s", timeout)
			} else {
				failure = errors.New("could not run a command")
			}
			break
		}
		if res.ExitCode != 0 {
			code = res.ExitCode
			failure = fmt.Errorf("a command exited with code %d", code)
			break
		}
	}
	tail := outputTail(out.String())
	core.PluginSetupReport(parent, ps.Plugin, tail, code)
	if failure != nil {
		return fmt.Errorf("plugin setup of %s: %w: %s", ps.Plugin, failure, tail)
	}
	return nil
}
