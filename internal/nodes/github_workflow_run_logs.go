package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitHubWorkflowRunLogs reads the logs of a GitHub workflow run.
type GitHubWorkflowRunLogs struct {
	def  core.NodeDef
	logs WorkflowRunLogReader
}

// NewGitHubWorkflowRunLogs returns the github.workflow_run_logs node type.
func NewGitHubWorkflowRunLogs(def core.NodeDef, logs WorkflowRunLogReader) *GitHubWorkflowRunLogs {
	return &GitHubWorkflowRunLogs{def: def, logs: logs}
}

// Ports returns the declared ports.
func (n *GitHubWorkflowRunLogs) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks run, repo, failed_only and job.
func (n *GitHubWorkflowRunLogs) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute reads the logs in one durable step and outputs logs and jobs.
func (n *GitHubWorkflowRunLogs) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, id, err := parseRunRef(str(attrs, "run"), str(attrs, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	job := str(attrs, "job")
	failedOnly, _ := attrs["failed_only"].(bool)
	out, err := effect(ctx, x, spec, "logs", func(ctx context.Context) (any, error) {
		r, err := n.logs.Logs(ctx, repo, id, job, failedOnly)
		if err != nil {
			return nil, fmt.Errorf("logs of run %d of %s: %w", id, repo, err)
		}
		jobs := make([]any, 0, len(r.Jobs))
		for _, j := range r.Jobs {
			jobs = append(jobs, map[string]any{"id": j.ID, "name": j.Name, "workflow": j.Workflow, "conclusion": j.Conclusion})
		}
		return map[string]any{"logs": r.Logs, "jobs": jobs}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
