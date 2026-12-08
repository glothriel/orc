package cp_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
)

func (f *apiFixture) seedTree(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	types := core.NewRegistry[core.NodeType]()
	require.NoError(t, types.Register("github.pr", nodes.NewGitHubPR(nil, nil, nil, nil)))
	f.api = cp.NewAPI(cp.APIDeps{WorkflowRuns: f.workflowRuns, Workflows: f.defs, NodeRuns: f.runs, Maps: f.maps, JobEvents: f.jobEvents,
		Subscriptions: f.subs, NodeTypes: types, Broadcaster: f.hub}, cp.APIConfig{Username: "admin", Password: "pw"})
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "root", Hash: "hr", Nodes: []core.NodeSpec{{ID: "fan", Type: "map"}}}))
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "kid", Hash: "hk", Nodes: []core.NodeSpec{
		{ID: "human", Type: "wait"}, {ID: "build", Type: "check"}, {ID: "pr", Type: "github.pr"}, {ID: "fan", Type: "map"}}}))
	mk := func(id, parent, hash string, status core.WorkflowRunStatus, upd time.Duration) {
		require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: id, WorkflowName: "kid", WorkflowHash: hash, ParentID: parent,
			Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0.Add(upd)}))
		if status != core.WorkflowRunRunning {
			require.NoError(t, f.writer.Finish(ctx, id, core.WorkflowRunEnd{Status: status, At: t0.Add(upd)}))
		}
	}
	at := func(id, node string) {
		require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: id, Node: "x"}))
		require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: id, NodeID: node, Number: 1, Status: core.NodeRunRunning, StartedAt: t0}))
	}
	mk("r/1", "", "hr", core.WorkflowRunRunning, 0)
	at("r/1", "fan")
	mk("r/1/a", "r/1", "hk", core.WorkflowRunRunning, 5*time.Second)
	at("r/1/a", "human")
	mk("r/1/b", "r/1", "hk", core.WorkflowRunRunning, 4*time.Second)
	at("r/1/b", "human")
	mk("r/1/c", "r/1", "hk", core.WorkflowRunRunning, 3*time.Second)
	at("r/1/c", "fan")
	mk("r/1/c/g", "r/1/c", "hk", core.WorkflowRunRunning, 2*time.Second)
	at("r/1/c/g", "build")
	mk("r/1/d", "r/1", "hk", core.WorkflowRunSuccess, time.Second)
	for _, id := range []string{"r/1/a", "r/1/b"} {
		require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: id + "/human/1", WorkflowRunID: id, Events: []core.EventFilter{{Type: "github.pr_merged"}}}))
	}
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "r/1/a", NodeID: "pr", Number: 1, Status: core.NodeRunDone,
		Output: map[string]any{"url": "https://github.com/org/repo/pull/9"}, StartedAt: t0}))
	for id, n := range map[string]string{"r/1/c/g": "10", "r/1/d": "11", "r/1/b": "9"} {
		require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: id, NodeID: "pr", Number: 1, Status: core.NodeRunDone,
			Output: map[string]any{"url": "https://github.com/org/repo/pull/" + n}, StartedAt: t0}))
	}
	require.NoError(t, f.maps.Upsert(ctx, core.MapExpansion{WorkflowRunID: "r/1", NodeID: "fan", Run: "kid", Items: []core.MapItem{
		{Key: "a", ChildID: "r/1/a", Status: core.MapItemRunning}}}))
}

func TestAPIListTree(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seedTree(t)
	var list []cp.WorkflowRunView
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs?tree=1", &list))
	require.Len(t, list, 1)
	root := list[0]
	require.Equal(t, cp.AttentionWaiting, root.Attention.State, "the root keeps its bubbled attention")
	require.Equal(t, "r/1/a", root.Attention.Path[0].WorkflowRun)
	require.True(t, *root.Matches)
	ids, states := []string{}, map[string]string{}
	for _, c := range root.Children {
		ids = append(ids, c.ID)
		states[c.ID] = c.Attention.State
	}
	require.Equal(t, []string{"r/1/a", "r/1/b", "r/1/c", "r/1/d"}, ids, "most recent first; both waiting children listed")
	require.Equal(t, map[string]string{"r/1/a": "waiting", "r/1/b": "waiting", "r/1/c": "working", "r/1/d": "done"}, states)
	require.True(t, *root.Children[0].Matches)
	require.True(t, *root.Children[1].Matches)
	require.False(t, *root.Children[3].Matches)
	require.Equal(t, map[string]int{"waiting": 2, "working": 2, "done": 1}, root.Counts)
	c := root.Children[2]
	require.Len(t, c.Children, 1)
	require.Equal(t, "r/1/c/g", c.Children[0].ID)
	require.Equal(t, cp.AttentionWorking, c.Children[0].Attention.State)
	require.Equal(t, map[string]int{"working": 1}, c.Counts)
	require.Empty(t, c.Children[0].Counts)

	pr := core.Link{Label: "Pull request", URL: "https://github.com/org/repo/pull/9", System: "github", Kind: core.LinkKindPullRequest}
	require.Equal(t, []core.Link{pr}, root.Children[0].Links)
	gpr := core.Link{Label: "Pull request", URL: "https://github.com/org/repo/pull/10", System: "github", Kind: core.LinkKindPullRequest}
	require.Equal(t, []core.Link{gpr}, c.Links, "the grandchild's PR reaches its parent")
	require.Equal(t, []core.Link{pr, gpr}, root.Links, "active children's and grandchildren's PRs bubble up; pull/9 is on two children but listed once")
	require.NotContains(t, root.Links, core.Link{Label: "Pull request", URL: "https://github.com/org/repo/pull/11", System: "github", Kind: core.LinkKindPullRequest},
		"a done child's PR does not bubble")

	f.get(t, "/api/workflow-runs?tree=1&filter=done", &list)
	require.False(t, *list[0].Matches)
	require.True(t, *list[0].Children[3].Matches)
}

func TestAPIListNoTree(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seedTree(t)
	var list []cp.WorkflowRunView
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs", &list))
	require.Len(t, list, 1)
	require.Nil(t, list[0].Children)
	require.Nil(t, list[0].Counts)
	require.Nil(t, list[0].Matches)
}
