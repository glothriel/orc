package github_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
)

func TestWorkflowRunLogReader(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	var base string
	mux.HandleFunc("/repos/org/api/actions/runs/7/jobs", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		_, _ = fmt.Fprint(w, `{"jobs":[{"id":1,"name":"build","workflow_name":"ci","conclusion":"success"},{"id":2,"name":"test","workflow_name":"ci","conclusion":"failure"}]}`)
	})
	mux.HandleFunc("/repos/org/api/actions/jobs/1/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, base+"/signed/1", http.StatusFound)
	})
	mux.HandleFunc("/signed/1", func(w http.ResponseWriter, r *http.Request) {
		require.Empty(t, r.Header.Get("Authorization"))
		_, _ = fmt.Fprint(w, "built\n")
	})
	mux.HandleFunc("/repos/org/api/actions/jobs/2/logs", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "boom\n") })
	mux.HandleFunc("/repos/org/api/actions/runs/8/jobs", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not Found", http.StatusNotFound)
	})
	mux.HandleFunc("/repos/org/api/actions/runs/9/jobs", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no access", http.StatusForbidden)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	base = srv.URL
	l := github.NewWorkflowRunLogReader(github.NewClient(srv.URL, "tok", nil), []string{"org/api"})

	all, err := l.Logs(ctx, "org/api", 7, "", false)
	require.NoError(t, err)
	require.Len(t, all.Jobs, 2)
	require.Contains(t, all.Logs, "=== ci / build ===\nbuilt\n")
	require.Contains(t, all.Logs, "=== ci / test ===\nboom\n")

	failed, err := l.Logs(ctx, "org/api", 7, "", true)
	require.NoError(t, err)
	require.Equal(t, []core.WorkflowRunJob{{ID: 2, Name: "test", Workflow: "ci", Conclusion: "failure"}}, failed.Jobs)

	one, err := l.Logs(ctx, "org/api", 7, "build", false)
	require.NoError(t, err)
	require.Len(t, one.Jobs, 1)

	_, err = l.Logs(ctx, "org/api", 8, "", false)
	require.ErrorContains(t, err, "not found")
	_, err = l.Logs(ctx, "org/api", 9, "", false)
	require.ErrorContains(t, err, "forbidden")
	_, err = l.Logs(ctx, "other/repo", 7, "", false)
	require.ErrorIs(t, err, core.ErrInvalidInput)
}
