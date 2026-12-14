package handlers

import (
	"context"
	"fmt"
	"strings"

	"orc/internal/core"
)

// Tag creates a git tag on a commit of the remote and pushes it.
type Tag struct {
	sandboxes core.WorkflowRunSandboxes
	base      Base
}

// NewTag returns the git.tag handler; it may push the one tag of the job.
func NewTag(sandboxes core.WorkflowRunSandboxes, base Base) *Tag {
	return &Tag{sandboxes: sandboxes, base: base}
}

type tagParams struct {
	Name    string `json:"name"`
	Target  string `json:"target"`
	Message string `json:"message"`
}

func tagFailed(format string, args ...any) core.JobResult {
	return core.JobResult{Status: core.JobFailed, Port: "failed", Error: fmt.Sprintf(format, args...)}
}

// Handle fetches the remote, resolves the target to a commit, creates the
// tag (annotated with a message) and pushes it. Domain failures are a
// JobFailed result; the workspace's branch and tree are not touched.
func (t *Tag) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	prm, err := params[tagParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	repo, err := ws.Target()
	if err != nil {
		return core.JobResult{}, err
	}
	access := t.base.access(job.ID, ws, nil)
	if prm.Name != "" {
		access.Push = []core.PushRef{{Repo: repo.Repo, Tag: prm.Name}}
	}
	exec, done, err := execWith(ctx, t.sandboxes, job, access)
	if err != nil {
		return core.JobResult{}, err
	}
	defer done()
	dir := repo.Path

	if prm.Name == "" {
		return tagFailed("tag name is empty"), nil
	}
	if _, code, err := git(ctx, exec, dir, "check-ref-format", "refs/tags/"+prm.Name); err != nil {
		return core.JobResult{}, err
	} else if code != 0 || strings.HasPrefix(prm.Name, "-") {
		return tagFailed("%q is not a valid tag name", prm.Name), nil
	}
	if out, code, err := git(ctx, exec, dir, "fetch", "--prune", "origin"); err != nil {
		return core.JobResult{}, err
	} else if code != 0 {
		return tagFailed("fetch origin: %s", strings.TrimSpace(out)), nil
	}

	target := prm.Target
	if target == "" {
		target = repo.Manifest.Base
	}
	sha := ""
	for _, cand := range []string{"origin/" + target, target} {
		if strings.HasPrefix(cand, "-") {
			continue
		}
		out, code, err := git(ctx, exec, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", cand+"^{commit}")
		if err != nil {
			return core.JobResult{}, err
		}
		if code == 0 {
			sha = strings.TrimSpace(out)
			break
		}
	}
	if sha == "" {
		return tagFailed("target %q does not resolve to a commit", target), nil
	}

	if _, code, err := git(ctx, exec, dir, "rev-parse", "--verify", "--quiet", "refs/tags/"+prm.Name); err != nil {
		return core.JobResult{}, err
	} else if code == 0 {
		return tagFailed("tag %q already exists", prm.Name), nil
	}
	remoteTags, code, err := git(ctx, exec, dir, "ls-remote", "--tags", "origin", "refs/tags/"+prm.Name)
	if err != nil {
		return core.JobResult{}, err
	}
	if code != 0 {
		return tagFailed("ls-remote origin: %s", strings.TrimSpace(remoteTags)), nil
	}
	if strings.TrimSpace(remoteTags) != "" {
		return tagFailed("tag %q already exists on the remote", prm.Name), nil
	}

	args := []string{"tag", prm.Name, sha}
	if prm.Message != "" {
		args = []string{"tag", "-a", "-m", prm.Message, prm.Name, sha}
	}
	if out, code, err := git(ctx, exec, dir, args...); err != nil {
		return core.JobResult{}, err
	} else if code != 0 {
		return tagFailed("create tag %q: %s", prm.Name, strings.TrimSpace(out)), nil
	}
	if out, code, err := git(ctx, exec, dir, "push", "origin", "refs/tags/"+prm.Name+":refs/tags/"+prm.Name); err != nil {
		return core.JobResult{}, err
	} else if code != 0 {
		if _, err := mustGit(ctx, exec, dir, "tag", "-d", prm.Name); err != nil {
			return core.JobResult{}, err
		}
		return tagFailed("push tag %q: %s", prm.Name, strings.TrimSpace(out)), nil
	}
	return core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{"name": prm.Name, "sha": sha, "repo": repo.Repo}}, nil
}
