// Package host is the sandbox driver without isolation: commands run as
// processes of the worker's user in a directory of their own, and the
// gateways listen on the host's loopback. It is the local mode, and the
// reference for what every driver does.
package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"

	"orc/internal/core"
)

// outputDelay is how long Exec waits for output after the command exited
// (a child it left running may hold its stdout).
const outputDelay = 2 * time.Second

// Driver creates host sandboxes under Root.
type Driver struct {
	// Root holds a directory per sandbox (the default directory of its
	// commands).
	Root string
}

var _ core.SandboxDriver = Driver{}

// Create makes the sandbox's directory.
func (d Driver) Create(_ context.Context, spec core.SandboxSpec) (core.Sandbox, error) {
	if spec.ID == "" || filepath.Base(spec.ID) != spec.ID {
		return nil, fmt.Errorf("host sandbox: bad id %q", spec.ID)
	}
	dir := filepath.Join(d.Root, spec.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("host sandbox: %w", err)
	}
	return &sandbox{dir: dir, gateways: spec.Gateways}, nil
}

type sandbox struct {
	dir      string
	gateways []string
	mu       sync.Mutex
	lis      []net.Listener
}

// Listen listens on a free loopback port.
func (s *sandbox) Listen(gateway string) (net.Listener, string, error) {
	if !slices.Contains(s.gateways, gateway) {
		return nil, "", fmt.Errorf("host sandbox: gateway %s is not in the spec", gateway)
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("host sandbox: %w", err)
	}
	s.mu.Lock()
	s.lis = append(s.lis, lis)
	s.mu.Unlock()
	return lis, lis.Addr().String(), nil
}

// Exec runs the command with the worker's environment plus spec.Env.
func (s *sandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	if len(spec.Args) == 0 {
		return 0, errors.New("host sandbox: no command")
	}
	cmd := exec.CommandContext(ctx, spec.Args[0], spec.Args[1:]...) //nolint:gosec // the sandbox runs what it is given
	cmd.Dir = s.dir
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
		if !filepath.IsAbs(spec.Dir) {
			cmd.Dir = filepath.Join(s.dir, spec.Dir)
		}
	}
	cmd.Env = os.Environ()
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+spec.Env[k])
	}
	// its own process group, killed whole on cancel (the command's
	// children too); output still held by a child after the command exits
	// is cut after outputDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = outputDelay
	cmd.Stdout, cmd.Stderr = spec.Stdout, spec.Stderr
	// stdin through a pipe of ours: Wait closes it when the command exits
	// and does not wait for spec.Stdin to end
	var stdin io.WriteCloser
	if spec.Stdin != nil {
		p, err := cmd.StdinPipe()
		if err != nil {
			return 0, fmt.Errorf("host sandbox: %w", err)
		}
		stdin = p
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("host sandbox: %w", err)
	}
	if stdin != nil {
		go func() {
			_, _ = io.Copy(stdin, spec.Stdin)
			_ = stdin.Close()
		}()
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("host sandbox: %w", ctx.Err())
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	case errors.Is(err, exec.ErrWaitDelay):
		return cmd.ProcessState.ExitCode(), nil
	case err != nil:
		return 0, fmt.Errorf("host sandbox: %w", err)
	}
	return 0, nil
}

// Destroy closes the listeners and removes the directory.
func (s *sandbox) Destroy(context.Context) error {
	s.mu.Lock()
	lis := s.lis
	s.lis = nil
	s.mu.Unlock()
	for _, l := range lis {
		_ = l.Close()
	}
	if err := os.RemoveAll(s.dir); err != nil {
		return fmt.Errorf("host sandbox: %w", err)
	}
	return nil
}

// Recover removes every sandbox directory under Root. Processes a previous
// worker left running are not tracked (the host driver isolates nothing)
// and are not killed.
func (d Driver) Recover(context.Context) ([]string, error) {
	entries, err := os.ReadDir(d.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("host sandbox: recover: %w", err)
	}
	var ids []string
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(d.Root, e.Name())); err != nil {
			errs = append(errs, err)
			continue
		}
		ids = append(ids, e.Name())
	}
	if err := errors.Join(errs...); err != nil {
		return ids, fmt.Errorf("host sandbox: recover: %w", err)
	}
	return ids, nil
}

// Attach finds nothing: host sandboxes do not sleep and Recover destroyed
// them all.
func (d Driver) Attach(context.Context, core.SandboxSpec) (core.Sandbox, error) {
	return nil, core.ErrSandboxGone
}
