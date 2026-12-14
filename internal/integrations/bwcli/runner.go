package bwcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// commandTimeout bounds one bw command.
const commandTimeout = 60 * time.Second

// kind classifies a failed bw command by what bw answered.
type kind int

const (
	kindOther kind = iota
	kindLocked
	kindNotLoggedIn
	kindMultiple
	kindNotFound
)

// cmdError is a failed bw command. It holds the subcommand, a class and the
// exit status only: bw stdout and stderr may carry secrets and are never
// copied.
type cmdError struct {
	sub  string
	kind kind
	exit int
}

func (e *cmdError) Error() string {
	switch e.kind {
	case kindLocked:
		return fmt.Sprintf("bw %s: the vault is locked", e.sub)
	case kindNotLoggedIn:
		return fmt.Sprintf("bw %s: not logged in", e.sub)
	case kindMultiple:
		return fmt.Sprintf("bw %s: more than one result", e.sub)
	case kindNotFound:
		return fmt.Sprintf("bw %s: not found", e.sub)
	}
	if e.exit < 0 {
		return fmt.Sprintf("bw %s: the command could not be run", e.sub)
	}
	return fmt.Sprintf("bw %s: failed with exit status %d", e.sub, e.exit)
}

// runner runs bw with exactly the given environment.
type runner interface {
	Run(ctx context.Context, env []string, args ...string) ([]byte, error)
}

// commandRunner execs the binary.
type commandRunner struct{ binary string }

// subcommand names the bw subcommand of args for errors.
func subcommand(args []string) string {
	switch args[0] {
	case "config", "get", "list":
		if len(args) > 1 {
			return args[0] + " " + args[1]
		}
	}
	return args[0]
}

func (r commandRunner) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("bw %s: %w", subcommand(args), ctx.Err())
	}
	ce := &cmdError{sub: subcommand(args), exit: -1}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		ce.exit = ee.ExitCode()
	}
	out := strings.ToLower(stdout.String() + stderr.String())
	switch {
	case strings.Contains(out, "not logged in"):
		ce.kind = kindNotLoggedIn
	case strings.Contains(out, "locked"):
		ce.kind = kindLocked
	case strings.Contains(out, "more than one result"):
		ce.kind = kindMultiple
	case strings.Contains(out, "not found"):
		ce.kind = kindNotFound
	}
	return nil, ce
}
