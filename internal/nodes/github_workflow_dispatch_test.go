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

func TestGitHubWorkflowDispatchExecute(t *testing.T) {
	ctx := context.Background()
	runs := nodemocks.NewMockWorkflowRuns(gomock.NewController(t))
	typ := nodes.NewGitHubWorkflowDispatch(ghdef("github.workflow_dispatch"), runs)
	runs.EXPECT().Dispatch(gomock.Any(), "org/api", "ci.yml", "", map[string]string{"n": "1", "s": "x"}, "inst/n/2").
		Return(core.GitHubWorkflowRun{Repo: "org/api", ID: 7, URL: "https://github.com/org/api/actions/runs/7"}, nil)
	out, err := typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_dispatch",
		map[string]any{"repo": "org/api", "workflow": "ci.yml", "inputs": map[string]any{"n": 1, "s": "x"}}))
	require.NoError(t, err)
	declared(t, ghdef("github.workflow_dispatch"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "org/api", out.Output["repo"])
	require.EqualValues(t, 7, out.Output["run_id"])
	require.Equal(t, "https://github.com/org/api/actions/runs/7", out.Output["url"])

	runs.EXPECT().Dispatch(gomock.Any(), "org/api", "12", "dev", map[string]string{}, gomock.Any()).Return(core.GitHubWorkflowRun{}, errors.New("boom"))
	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.workflow_dispatch",
		map[string]any{"repo": "org/api", "workflow": float64(12), "ref": "dev"}))
	require.ErrorContains(t, err, "boom")

	require.Equal(t, []string{"done", "failed"}, typ.Ports(spec("x", nil)))
	require.NotEmpty(t, typ.Validate(spec("github.workflow_dispatch", map[string]any{"repo": "a/b"}), vc(t)), "workflow is required")
	require.NotEmpty(t, typ.Validate(spec("github.workflow_dispatch", map[string]any{"workflow": "a"}), vc(t)), "repo is required")
	require.Empty(t, typ.Validate(spec("github.workflow_dispatch", map[string]any{"repo": "a/b", "workflow": "a", "ref": "x", "inputs": map[string]any{}}), vc(t)))
}
