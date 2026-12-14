package github_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

func newRuns(t *testing.T, apiURL string) (*github.WorkflowRuns, *fake.GitHub) {
	t.Helper()
	gh := fake.New(sysmem.NewClock(t0()), "my-bot", "tok")
	t.Cleanup(gh.Close)
	gh.SetRepo("org/api", "main", "")
	c := github.NewClient(gh.Server().URL, "tok", nil)
	w := github.NewWorkflowRuns(c, []string{"org/api"}, apiURL)
	w.FindTimeout, w.FindInterval = 150*time.Millisecond, 10*time.Millisecond
	return w, gh
}

func TestWorkflowRunsDispatchDetails(t *testing.T) {
	ctx := context.Background()
	w, gh := newRuns(t, "")
	gh.DeclareWorkflowInputs("org/api", "ci.yml", "env")
	r, err := w.Dispatch(ctx, "org/api", "ci.yml", "", map[string]string{"env": "prod"}, "id1")
	require.NoError(t, err)
	require.Equal(t, "org/api", r.Repo)
	require.NotZero(t, r.ID)
	require.Contains(t, r.URL, "/actions/runs/")

	_, err = w.Dispatch(ctx, "org/api", "ci.yml", "main", map[string]string{"bad": "x"}, "id2")
	require.ErrorContains(t, err, "422")
}

func TestWorkflowRunsDispatchNoDetails(t *testing.T) {
	w, gh := newRuns(t, "")
	gh.DeclareWorkflowInputs("org/api", "ci.yml")
	gh.NoRunDetails()
	_, err := w.Dispatch(context.Background(), "org/api", "ci.yml", "main", nil, "id")
	require.ErrorContains(t, err, "no run details")
}

func TestWorkflowRunsDispatchFallback(t *testing.T) {
	ctx := context.Background()
	w, gh := newRuns(t, "https://ghe.example/api/v3")
	gh.DeclareWorkflowInputs("org/api", "ci.yml", github.DispatchIDInput)
	gh.NoRunDetails()
	r, err := w.Dispatch(ctx, "org/api", "ci.yml", "", nil, "abc")
	require.NoError(t, err)
	require.NotZero(t, r.ID)
	require.Equal(t, 1, gh.Dispatched())

	again, err := w.Dispatch(ctx, "org/api", "ci.yml", "", nil, "abc")
	require.NoError(t, err)
	require.Equal(t, r.ID, again.ID)
	require.Equal(t, 1, gh.Dispatched(), "a replay does not dispatch twice")

	other, err := w.Dispatch(ctx, "org/api", "ci.yml", "", nil, "def")
	require.NoError(t, err)
	require.NotEqual(t, r.ID, other.ID)
}

func TestWorkflowRunsDispatchFallbackErrors(t *testing.T) {
	ctx := context.Background()
	w, gh := newRuns(t, "https://ghe.example/api/v3")
	gh.DeclareWorkflowInputs("org/api", "plain.yml")
	_, err := w.Dispatch(ctx, "org/api", "plain.yml", "main", nil, "abc")
	require.ErrorContains(t, err, github.DispatchIDInput)

	// declared, but no run-name uses it: no run carries the id
	gh.DeclareWorkflowInputs("org/api", "named.yml", github.DispatchIDInput)
	gh.UntitledRuns()
	_, err = w.Dispatch(ctx, "org/api", "named.yml", "main", nil, "abc")
	require.ErrorContains(t, err, "no GitHub workflow run")
}

func TestWorkflowRunsRepoOutsideRepos(t *testing.T) {
	w, _ := newRuns(t, "")
	_, err := w.Dispatch(context.Background(), "other/x", "ci.yml", "main", nil, "id")
	require.True(t, errors.Is(err, core.ErrInvalidInput))
}
