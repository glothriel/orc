// Package sys provides the real Clock, IDGen and Exec implementations.
package sys

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"orc/internal/core"
)

// Clock is the wall clock.
type Clock struct{}

// NewClock returns the wall clock.
func NewClock() Clock { return Clock{} }

// Now returns the current time.
func (Clock) Now() time.Time { return time.Now() }

// After waits for d to elapse.
func (Clock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// IDGen generates random hex identifiers.
type IDGen struct{}

// NewIDGen returns a random ID generator.
func NewIDGen() IDGen { return IDGen{} }

// NewID returns 16 random bytes as hex.
func (IDGen) NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Exec runs external processes with os/exec.
type Exec struct{}

// NewExec returns the real process runner.
func NewExec() Exec { return Exec{} }

// Run runs the process and returns its exit code and output. A non-zero
// exit code is not an error.
func (Exec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	name, args := spec.Command, spec.Args
	if spec.Shell {
		name, args = "bash", []string{"-lc", spec.Command}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = spec.Dir
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := core.ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if ctx.Err() != nil {
		return res, fmt.Errorf("exec %s: %w", name, ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("exec %s: %w", name, err)
	}
	return res, nil
}
