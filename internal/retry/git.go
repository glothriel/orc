package retry

import (
	"context"
	"errors"
	"strings"

	"orc/internal/core"
)

// GitTransient reports whether the stderr of a failed git command shows a
// transient failure: the proxy's 503 (git prints only the status) or a
// connection-level failure. Other statuses, auth errors and a missing
// repository are not transient.
func GitTransient(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, p := range []string{
		"returned error: 503",
		"connection reset",
		"early eof",
		"unexpected disconnect",
		"connection timed out",
		"operation timed out",
		"rpc failed; curl 52",
		"rpc failed; curl 55",
		"rpc failed; curl 56",
		"rpc failed; curl 92",
		"failed to connect to 127.0.0.1",
		"could not connect to server",
	} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// GitNetwork reports whether git args run a network operation: clone, fetch,
// push or ls-remote. Global options before the subcommand are skipped.
func GitNetwork(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--exec-path":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			switch a {
			case "clone", "fetch", "push", "ls-remote":
				return true
			}
			return false
		}
	}
	return false
}

// RunGit runs spec with exec. A network git spec is repeated under the
// workspace policy when it exits non-zero with a transient stderr; an error of
// exec.Run is never repeated, and other specs run once. It returns the last
// attempt's result.
func RunGit(ctx context.Context, exec core.Exec, spec core.ExecSpec) (core.ExecResult, error) {
	if spec.Command != "git" || !GitNetwork(spec.Args) {
		return exec.Run(ctx, spec) //nolint:wrapcheck // the caller's error, unchanged
	}
	var res core.ExecResult
	err := Do(ctx, WorkspacePolicy(), func(ctx context.Context, _ int) (bool, error) {
		var runErr error
		res, runErr = exec.Run(ctx, spec)
		if runErr != nil {
			return false, runErr
		}
		if res.ExitCode != 0 && GitTransient(res.Stderr) {
			return true, errTransient
		}
		return false, nil
	})
	if errors.Is(err, errTransient) {
		return res, nil
	}
	return res, err
}

var errTransient = errors.New("transient git failure")
