// Package handlers holds one core.JobHandler per job kind.
package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"orc/internal/core"
)

// git runs git in dir and returns stdout, the exit code and an error only
// when git could not run.
func git(ctx context.Context, exec core.Exec, dir string, args ...string) (string, int, error) {
	res, err := exec.Run(ctx, core.ExecSpec{Command: "git", Args: args, Dir: dir})
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return res.Stdout + res.Stderr, res.ExitCode, nil
}

// mustGit runs git and fails on a non-zero exit.
func mustGit(ctx context.Context, exec core.Exec, dir string, args ...string) (string, error) {
	out, code, err := git(ctx, exec, dir, args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

// identity returns -c options with a fallback committer identity when
// git has none configured.
func identity(ctx context.Context, exec core.Exec, dir string) []string {
	if out, code, err := git(ctx, exec, dir, "config", "user.email"); err == nil && code == 0 && strings.TrimSpace(out) != "" {
		return nil
	}
	return []string{"-c", "user.name=orc", "-c", "user.email=orc@localhost"}
}

// dirty reports whether the worktree has changes or an unfinished merge.
func dirty(ctx context.Context, exec core.Exec, dir string) (bool, error) {
	out, err := mustGit(ctx, exec, dir, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	if out != "" {
		return true, nil
	}
	_, code, err := git(ctx, exec, dir, "rev-parse", "--verify", "--quiet", "MERGE_HEAD")
	if err != nil {
		return false, err
	}
	return code == 0, nil
}

// rebaseInProgress reports whether a rebase stopped in dir (on a
// conflict) and waits to be continued by git.rebase.
func rebaseInProgress(ctx context.Context, exec core.Exec, dir string) (bool, error) {
	for _, name := range []string{"rebase-merge", "rebase-apply"} {
		p, err := mustGit(ctx, exec, dir, "rev-parse", "--git-path", name)
		if err != nil {
			return false, err
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if _, err := os.Stat(p); err == nil {
			return true, nil
		}
	}
	return false, nil
}

// CommitAndPush commits every change (if any) with message and pushes the
// current branch (with force, --force-with-lease: the branch was
// rewritten by git.rebase). It returns the HEAD sha. A rebase in progress
// is an error: git.rebase finishes it.
func CommitAndPush(ctx context.Context, exec core.Exec, dir, message string, force bool) (string, error) {
	if r, err := rebaseInProgress(ctx, exec, dir); err != nil {
		return "", err
	} else if r {
		return "", errors.New("a rebase is in progress: git.rebase continues it")
	}
	d, err := dirty(ctx, exec, dir)
	if err != nil {
		return "", err
	}
	if d {
		if _, err := mustGit(ctx, exec, dir, "add", "-A"); err != nil {
			return "", err
		}
		args := append(identity(ctx, exec, dir), "commit", "--no-verify", "-m", message)
		if _, err := mustGit(ctx, exec, dir, args...); err != nil {
			return "", err
		}
	}
	branch, err := mustGit(ctx, exec, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	args := []string{"push", "-u", "origin", branch}
	if force {
		args = []string{"push", "--force-with-lease", "-u", "origin", branch}
	}
	if _, err := mustGit(ctx, exec, dir, args...); err != nil {
		return "", err
	}
	return mustGit(ctx, exec, dir, "rev-parse", "HEAD")
}

func params[T any](job core.Job) (T, error) {
	var p T
	if len(job.Params) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(job.Params, &p); err != nil {
		return p, fmt.Errorf("job params: %w", err)
	}
	return p, nil
}
