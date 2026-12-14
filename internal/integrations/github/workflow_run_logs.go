package github

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// WorkflowRunLogReader reads the logs of GitHub workflow runs on the control
// plane, with the plugin's token.
type WorkflowRunLogReader struct {
	reader LogReader
	repos  []string
}

// NewWorkflowRunLogReader returns the log boundary; repos are the patterns
// of plugins.github.repos.
func NewWorkflowRunLogReader(c *Client, repos []string) *WorkflowRunLogReader {
	return &WorkflowRunLogReader{reader: LogReader{Get: c.get}, repos: repos}
}

// Logs reads the logs of one GitHub workflow run.
func (w *WorkflowRunLogReader) Logs(ctx context.Context, repo string, run int64, job string, failedOnly bool) (core.WorkflowRunLogs, error) {
	if !core.MatchAnyRepo(w.repos, repo) {
		return core.WorkflowRunLogs{}, fmt.Errorf("%w: repository %s is not among plugins.github.repos", core.ErrInvalidInput, repo)
	}
	text, jobs, err := w.reader.Read(ctx, repo, []int64{run}, RunLogOptions{FailedOnly: failedOnly, Job: job})
	if err != nil {
		return core.WorkflowRunLogs{}, err
	}
	out := core.WorkflowRunLogs{Logs: text}
	for _, j := range jobs {
		out.Jobs = append(out.Jobs, core.WorkflowRunJob{ID: j.ID, Name: j.Name, Workflow: j.Workflow, Conclusion: j.Conclusion})
	}
	return out, nil
}
