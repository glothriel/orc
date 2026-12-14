package nodes_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/nodes"
	nodemocks "orc/internal/nodes/mocks"
)

func TestGitHubWorkflowRunLogsExecute(t *testing.T) {
	ctx := context.Background()
	logs := nodemocks.NewMockWorkflowRunLogReader(gomock.NewController(t))
	typ := nodes.NewGitHubWorkflowRunLogs(ghdef("github.workflow_run_logs"), logs)

	res := core.WorkflowRunLogs{Logs: "=== ci / build ===\nboom\n", Jobs: []core.WorkflowRunJob{{ID: 5, Name: "build", Workflow: "ci", Conclusion: "failure"}}}
	logs.EXPECT().Logs(gomock.Any(), "org/api", int64(42), "", false).Return(res, nil)
	out, err := typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_run_logs", map[string]any{"run": "42", "repo": "org/api"}))
	require.NoError(t, err)
	declared(t, ghdef("github.workflow_run_logs"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, res.Logs, out.Output["logs"])
	require.Len(t, out.Output["jobs"], 1)

	// a URL, as of github.pr_ci_failed or github.workflow_dispatch
	logs.EXPECT().Logs(gomock.Any(), "org/api", int64(7), "build", true).Return(core.WorkflowRunLogs{}, nil)
	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_run_logs", map[string]any{
		"run": "https://github.com/org/api/actions/runs/7", "job": "build", "failed_only": true}))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)

	logs.EXPECT().Logs(gomock.Any(), "org/api", int64(9), "", false).Return(core.WorkflowRunLogs{}, core.ErrNotFound)
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_run_logs", map[string]any{"run": "9", "repo": "org/api"}))
	require.ErrorIs(t, err, core.ErrNotFound)

	logs.EXPECT().Logs(gomock.Any(), "x/y", int64(9), "", false).Return(core.WorkflowRunLogs{}, errors.New("forbidden"))
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_run_logs", map[string]any{"run": "9", "repo": "x/y"}))
	require.ErrorContains(t, err, "forbidden")

	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_run_logs", map[string]any{"run": "9"}))
	require.ErrorContains(t, err, "repo is required")

	require.Equal(t, []string{"done", "failed"}, typ.Ports(spec("x", nil)))
	require.NotEmpty(t, typ.Validate(spec("github.workflow_run_logs", map[string]any{"repo": "a/b"}), vc(t)), "run is required")
	require.NotEmpty(t, typ.Validate(spec("github.workflow_run_logs", map[string]any{"run": "1", "failed_only": "x"}), vc(t)))
	require.Empty(t, typ.Validate(spec("github.workflow_run_logs", map[string]any{"run": "1", "repo": "a/b", "job": "x", "failed_only": true}), vc(t)))
}
