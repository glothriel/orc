package core

import (
	"context"
	"fmt"
	"strings"
)

// File operations through an Exec: how the worker touches files inside a
// sandbox (POSIX sh and coreutils there).

// errExitMissing is the exit code of the scripts below for a missing
// file.
const errExitMissing = 3

// ReadFile returns a file's content; ok is false when it does not exist.
func ReadFile(ctx context.Context, exec Exec, path string) (content string, ok bool, err error) {
	res, err := exec.Run(ctx, ExecSpec{Command: "sh", Args: []string{"-c", `[ -e "$1" ] || exit 3; cat -- "$1"`, "sh", path}})
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", path, err)
	}
	switch res.ExitCode {
	case 0:
		return res.Stdout, true, nil
	case errExitMissing:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("read %s: exit %d: %s", path, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

// FileExists reports whether path exists.
func FileExists(ctx context.Context, exec Exec, path string) (bool, error) {
	res, err := exec.Run(ctx, ExecSpec{Command: "test", Args: []string{"-e", path}})
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", path, err)
	}
	return res.ExitCode == 0, nil
}

// WriteFile writes content to path (append: at its end), making its
// directory.
func WriteFile(ctx context.Context, exec Exec, path, content string, appendTo bool) error {
	redirect := ">"
	if appendTo {
		redirect = ">>"
	}
	return run(ctx, exec, "write "+path, `mkdir -p -- "$(dirname -- "$1")" && printf '%s' "$2" `+redirect+` "$1"`, path, content)
}

// MkdirAll makes a directory and its parents.
func MkdirAll(ctx context.Context, exec Exec, path string) error {
	return run(ctx, exec, "mkdir "+path, `mkdir -p -- "$1"`, path)
}

// Symlink makes link point to target unless link exists.
func Symlink(ctx context.Context, exec Exec, target, link string) error {
	return run(ctx, exec, "symlink "+link, `[ -e "$2" ] || [ -L "$2" ] || ln -s -- "$1" "$2"`, target, link)
}

// WorkDir returns the directory commands run in when ExecSpec.Dir is
// empty.
func WorkDir(ctx context.Context, exec Exec) (string, error) {
	res, err := exec.Run(ctx, ExecSpec{Command: "pwd", Args: []string{"-P"}})
	if err != nil {
		return "", fmt.Errorf("pwd: %w", err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("pwd: exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return strings.TrimSpace(res.Stdout), nil
}

func run(ctx context.Context, exec Exec, what, script string, args ...string) error {
	res, err := exec.Run(ctx, ExecSpec{Command: "sh", Args: append([]string{"-c", script, "sh"}, args...)})
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s: exit %d: %s", what, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}
