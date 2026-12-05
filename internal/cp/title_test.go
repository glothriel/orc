package cp_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/expr"
)

// TestAPITitle: the definition's title template is rendered with the
// workflow run input in the list and the detail; empty without a template,
// without the definition or when it does not render.
func TestAPITitle(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.api = cp.NewAPI(cp.APIDeps{WorkflowRuns: f.workflowRuns, Definitions: f.defs, NodeRuns: f.runs, Maps: f.maps, JobEvents: f.jobEvents,
		Broadcaster: f.hub, Eval: expr.New(0)}, cp.APIConfig{Username: "admin", Password: "pw"})
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Definition{Name: "task", Hash: "titled", Title: "{{input.task.id}}: {{input.task.title}}",
		Nodes: []core.NodeSpec{{ID: "done", Type: "end"}}}))
	require.NoError(t, f.defs.Put(ctx, core.Definition{Name: "plain", Hash: "untitled", Nodes: []core.NodeSpec{{ID: "done", Type: "end"}}}))
	mk := func(id, hash string, input map[string]any) {
		require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: id, DefinitionName: "d", DefinitionHash: hash, Input: input,
			Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	}
	mk("titled", "titled", map[string]any{"task": map[string]any{"id": "T1", "title": "Link icons"}})
	mk("broken", "titled", map[string]any{"other": 1})
	mk("plain", "untitled", map[string]any{"task": map[string]any{"title": "x"}})
	mk("gone", "missing", nil)
	want := map[string]string{"titled": "T1: Link icons", "broken": "", "plain": "", "gone": ""}

	var list []cp.WorkflowRunView
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs", &list))
	got := map[string]string{}
	for _, v := range list {
		got[v.ID] = v.Title
	}
	require.Equal(t, want, got)
	for id, title := range want {
		var d cp.WorkflowRunDetail
		require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape(id), &d))
		require.Equal(t, title, d.WorkflowRun.Title, id)
	}

	// without an evaluator there are no titles
	f.api = cp.NewAPI(cp.APIDeps{WorkflowRuns: f.workflowRuns, Definitions: f.defs, NodeRuns: f.runs, Maps: f.maps, JobEvents: f.jobEvents,
		Broadcaster: f.hub}, cp.APIConfig{Username: "admin", Password: "pw"})
	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/titled", &d))
	require.Empty(t, d.WorkflowRun.Title)
}
