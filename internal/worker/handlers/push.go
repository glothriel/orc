package handlers

import (
	"context"
	"errors"

	"orc/internal/core"
)

// Push commits what is left and pushes the branch.
type Push struct {
	sandboxes core.WorkflowRunSandboxes
	base      Base
}

// NewPush returns the git.push handler; it may push the branches of the
// workspace's writable repositories.
func NewPush(sandboxes core.WorkflowRunSandboxes, base Base) *Push {
	return &Push{sandboxes: sandboxes, base: base}
}

type pushParams struct {
	Message string `json:"message"`
	Force   bool   `json:"force"`
}

// Handle commits (when dirty or merging) and pushes (force: with lease);
// the result carries sha, repo and branch.
func (p *Push) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	prm, err := params[pushParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	repo, err := ws.Target()
	if err != nil {
		return core.JobResult{}, err
	}
	if prm.Message == "" {
		prm.Message = job.ID
	}
	exec, done, err := jobExec(ctx, p.sandboxes, p.base, job, ws, true, nil)
	if err != nil {
		return core.JobResult{}, err
	}
	defer done()
	sha, err := CommitAndPush(ctx, exec, repo.Path, prm.Message, prm.Force)
	if err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{"sha": sha, "repo": repo.Repo, "branch": repo.Branch}}, nil
}

// Release cleans up after the job's workflow run; the owner also destroys the sandbox.
type Release struct {
	ws        core.Workspaces
	sandboxes core.WorkflowRunSandboxes
}

// NewRelease returns the workspace.release handler.
func NewRelease(ws core.Workspaces, sandboxes core.WorkflowRunSandboxes) *Release {
	return &Release{ws: ws, sandboxes: sandboxes}
}

// Handle cleans the job's workflow run's workspace and, when that run is the
// sandbox owner, ends the sandbox; the cache disks return to the pool only for a workflow run that ended success. A child's release keeps the sandbox.
func (r *Release) Handle(ctx context.Context, job core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	owner := job.SandboxOwner()
	// the workspace first: a non-owner's cleanup needs the sandbox
	err := r.ws.Release(ctx, owner, job.WorkflowRunID)
	if owner == job.WorkflowRunID {
		err = errors.Join(err, r.sandboxes.Release(ctx, owner, job.Outcome == core.WorkflowRunSuccess))
	}
	if err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{}}, nil
}
