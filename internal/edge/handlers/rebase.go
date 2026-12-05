package handlers

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"orc/internal/core"
)

// Rebase puts the branch's own work on top of origin/<onto> as one commit.
type Rebase struct {
	sandboxes core.WorkflowRunSandboxes
}

// NewRebase returns the git.rebase handler.
func NewRebase(sandboxes core.WorkflowRunSandboxes) *Rebase { return &Rebase{sandboxes: sandboxes} }

// rebaseRun is one git.rebase job: its commands' Exec.
type rebaseRun struct {
	exec core.Exec
}

type rebaseParams struct {
	Onto    string `json:"onto"`
	Message string `json:"message"`
}

// Handle squashes the branch's own commits (and uncommitted changes) into
// one commit with the message and rebases it onto origin/<onto>:
//   - up-to-date: already one commit with the message on top of onto
//     (or no own work: the branch is reset to onto), nothing rewritten;
//   - rebased: the branch was rewritten (push it with force);
//   - conflict: the rebase stopped, conflicts listed in .orc/conflicts.md.
//
// Run again after the conflicts are resolved in the working tree: a rebase
// in progress is continued (rebased, or conflict once more).
func (r *Rebase) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	p, err := params[rebaseParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	if p.Onto == "" || strings.TrimSpace(p.Message) == "" {
		return core.JobResult{}, fmt.Errorf("git.rebase: onto and message are required")
	}
	repo, err := ws.Target()
	if err != nil {
		return core.JobResult{}, err
	}
	exec, done, err := jobExec(ctx, r.sandboxes, job, ws, false)
	if err != nil {
		return core.JobResult{}, err
	}
	defer done()
	return rebaseRun{exec: exec}.run(ctx, repo.Path, "origin/"+p.Onto, p.Message)
}

func (r rebaseRun) run(ctx context.Context, dir, onto, message string) (core.JobResult, error) {
	rebasing, err := rebaseInProgress(ctx, r.exec, dir)
	if err != nil {
		return core.JobResult{}, err
	}
	if rebasing {
		if _, err := mustGit(ctx, r.exec, dir, "add", "-A"); err != nil {
			return core.JobResult{}, err
		}
		action := "--continue"
		if _, code, err := git(ctx, r.exec, dir, "diff", "--cached", "--quiet"); err != nil {
			return core.JobResult{}, err
		} else if code == 0 {
			action = "--skip" // resolved to what onto has: no own change left
		} else if _, err := mustGit(ctx, r.exec, dir, append(identity(ctx, r.exec, dir), "commit", "--no-verify", "-m", message)...); err != nil {
			// committed here with the message as given: --continue would
			// clean it up as an edited message and drop lines starting
			// with "#" ("#53 T2: ..."), leaving it empty
			return core.JobResult{}, err
		}
		return r.finish(ctx, dir, onto, append(identity(ctx, r.exec, dir), "-c", "core.editor=true", "rebase", action))
	}
	ontoSHA, err := mustGit(ctx, r.exec, dir, "rev-parse", "--verify", onto)
	if err != nil {
		return core.JobResult{}, fmt.Errorf("git.rebase: %s: %w", onto, err)
	}
	if err := r.commitAll(ctx, dir, message); err != nil {
		return core.JobResult{}, err
	}
	base, err := mustGit(ctx, r.exec, dir, "merge-base", "HEAD", onto)
	if err != nil {
		return core.JobResult{}, err
	}
	count, err := mustGit(ctx, r.exec, dir, "rev-list", "--count", base+"..HEAD")
	if err != nil {
		return core.JobResult{}, err
	}
	own, _ := strconv.Atoi(count)
	head, err := mustGit(ctx, r.exec, dir, "rev-parse", "HEAD")
	if err != nil {
		return core.JobResult{}, err
	}
	if own == 0 {
		if head == ontoSHA {
			return upToDate(head), nil
		}
		// no own work: follow onto
		if _, err := mustGit(ctx, r.exec, dir, "reset", "--hard", onto); err != nil {
			return core.JobResult{}, err
		}
		return upToDate(ontoSHA), nil
	}
	if own == 1 && base == ontoSHA {
		msg, err := mustGit(ctx, r.exec, dir, "log", "-1", "--format=%B")
		if err != nil {
			return core.JobResult{}, err
		}
		if msg == strings.TrimSpace(message) {
			return upToDate(head), nil
		}
	}
	// squash the own commits into one
	if _, err := mustGit(ctx, r.exec, dir, "reset", "--soft", base); err != nil {
		return core.JobResult{}, err
	}
	if _, code, err := git(ctx, r.exec, dir, "diff", "--cached", "--quiet"); err != nil {
		return core.JobResult{}, err
	} else if code == 0 {
		// the own commits cancel out: no own work
		if _, err := mustGit(ctx, r.exec, dir, "reset", "--hard", onto); err != nil {
			return core.JobResult{}, err
		}
		return upToDate(ontoSHA), nil
	}
	if _, err := mustGit(ctx, r.exec, dir, append(identity(ctx, r.exec, dir), "commit", "--no-verify", "-m", message)...); err != nil {
		return core.JobResult{}, err
	}
	if base == ontoSHA {
		return r.rebased(ctx, dir)
	}
	return r.finish(ctx, dir, onto, append(identity(ctx, r.exec, dir), "rebase", onto))
}

// commitAll commits uncommitted changes, so they are part of the squash.
func (r rebaseRun) commitAll(ctx context.Context, dir, message string) error {
	d, err := dirty(ctx, r.exec, dir)
	if err != nil || !d {
		return err
	}
	if _, err := mustGit(ctx, r.exec, dir, "add", "-A"); err != nil {
		return err
	}
	_, err = mustGit(ctx, r.exec, dir, append(identity(ctx, r.exec, dir), "commit", "--no-verify", "-m", message)...)
	return err
}

// finish runs a rebase (or its continuation) and maps the outcome.
func (r rebaseRun) finish(ctx context.Context, dir, onto string, args []string) (core.JobResult, error) {
	out, code, err := git(ctx, r.exec, dir, args...)
	if err != nil {
		return core.JobResult{}, err
	}
	if code == 0 {
		return r.rebased(ctx, dir)
	}
	list, err := mustGit(ctx, r.exec, dir, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return core.JobResult{}, err
	}
	if list == "" {
		return core.JobResult{}, fmt.Errorf("rebase onto %s failed: %s", onto, strings.TrimSpace(out))
	}
	files := strings.Split(list, "\n")
	var md strings.Builder
	fmt.Fprintf(&md, "# Rebase conflicts with %s\n\n", onto)
	conflicts := make([]any, len(files))
	for i, f := range files {
		fmt.Fprintf(&md, "- %s\n", f)
		conflicts[i] = f
	}
	if err := writeConflicts(ctx, r.exec, dir, md.String()); err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "conflict", Output: map[string]any{"conflicts": conflicts}}, nil
}

func (r rebaseRun) rebased(ctx context.Context, dir string) (core.JobResult, error) {
	sha, err := mustGit(ctx, r.exec, dir, "rev-parse", "HEAD")
	if err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "rebased", Output: map[string]any{"sha": sha, "conflicts": []any{}}}, nil
}

func upToDate(sha string) core.JobResult {
	return core.JobResult{Status: core.JobOK, Port: "up-to-date", Output: map[string]any{"sha": sha, "conflicts": []any{}}}
}
