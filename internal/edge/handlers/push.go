package handlers

import (
	"context"
	"errors"

	"orc/internal/core"
)

// Push commits what is left and pushes the branch.
type Push struct {
	sandboxes core.WorkflowRunSandboxes
}

// NewPush returns the git.push handler; it may push the branches of the
// workspace's writable repositories.
func NewPush(sandboxes core.WorkflowRunSandboxes) *Push { return &Push{sandboxes: sandboxes} }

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
	exec, done, err := jobExec(ctx, p.sandboxes, job, ws, true)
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

// Release removes the worktrees and the sandbox of the job's workflow run.
type Release struct {
	ws        core.Workspaces
	sandboxes core.WorkflowRunSandboxes
}

// NewRelease returns the workspace.release handler.
func NewRelease(ws core.Workspaces, sandboxes core.WorkflowRunSandboxes) *Release {
	return &Release{ws: ws, sandboxes: sandboxes}
}

// Handle releases the workflow run's workspace and sandbox.
func (r *Release) Handle(ctx context.Context, job core.Job, _ core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	if err := errors.Join(r.sandboxes.Release(ctx, job.SandboxOwner()), r.ws.Release(ctx, job.WorkflowRunID)); err != nil {
		return core.JobResult{}, err
	}
	return core.JobResult{Status: core.JobOK, Port: "done", Output: map[string]any{}}, nil
}
