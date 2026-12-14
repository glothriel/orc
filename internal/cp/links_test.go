package cp_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/integrations/github"
	"orc/internal/nodes"
)

type subjectLinker struct{}

func (subjectLinker) SubjectLink(subject string) (core.Link, bool) {
	ref, ok := strings.CutPrefix(subject, "github:")
	if !ok {
		return core.Link{}, false
	}
	return core.Link{Label: ref, URL: "https://github.com/org/repo/issues/7", System: "github", Kind: core.LinkKindIssue}, true
}

func TestAPILinks(t *testing.T) {
	f := newAPIFixture(t, nil)
	types := core.NewRegistry[core.NodeType]()
	require.NoError(t, types.Register("github.pr", github.Plugin().Offline(nil).NodeTypes["github.pr"]))
	require.NoError(t, types.Register("wait", nodes.NewWait()))
	require.NoError(t, types.Register("git.push", nodes.NewGitPush()))
	api := cp.NewAPI(cp.APIDeps{WorkflowRuns: f.workflowRuns, Workflows: f.defs, NodeRuns: f.runs, Maps: f.maps, JobEvents: f.jobEvents,
		SubjectLinkers: []core.SubjectLinker{subjectLinker{}}, NodeTypes: types, Broadcaster: f.hub},
		cp.APIConfig{Username: "admin", Password: "pw"})
	f.api = api
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "d", Hash: "h", Nodes: []core.NodeSpec{{ID: "pr", Type: "github.pr"}, {ID: "other", Type: "unknown"}, {ID: "w", Type: "wait"}, {ID: "push", Type: "git.push"}}}))
	mk := func(id, subject string) {
		require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: id, WorkflowName: "d", WorkflowHash: "h", Subject: subject, Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	}
	mk("d/1", "github:org/repo#7")
	mk("d/2", "ABC-1")
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "d/3", ParentID: "d/1", WorkflowName: "d", WorkflowHash: "h", Subject: "github:org/repo#8", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	run := func(node string, out map[string]any) {
		require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "d/1", NodeID: node, Number: 1, Status: core.NodeRunDone, Output: out, StartedAt: t0.Add(time.Second)}))
	}
	run("pr", map[string]any{"url": "https://github.com/org/repo/pull/9"})
	run("other", map[string]any{"url": "https://x"})
	run("w", map[string]any{"url": ""})
	run("push", map[string]any{"sha": "abcdef1234", "repo": "org/repo", "branch": "orc/x"})

	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape("d/1"), &d))
	require.Equal(t, []core.Link{{Label: "org/repo#7", URL: "https://github.com/org/repo/issues/7", System: "github", Kind: core.LinkKindIssue}}, d.WorkflowRun.Links)
	links := map[string][]core.Link{}
	effects := map[string][]core.Effect{}
	for _, r := range d.NodeRuns {
		links[r.Node] = r.Links
		effects[r.Node] = r.Effects
	}
	require.Equal(t, []core.Effect{{Kind: core.EffectKindCommit, Label: "Commit abcdef1 pushed"}, {Kind: core.EffectKindBranch, Label: "Branch org/repo:orc/x pushed"}}, effects["push"])
	require.Empty(t, effects["pr"])
	require.Equal(t, []core.Link{{Label: "Pull request", URL: "https://github.com/org/repo/pull/9", System: "github", Kind: core.LinkKindPullRequest}}, links["pr"])
	require.Empty(t, links["other"], "unknown node type")
	require.Empty(t, links["w"], "no linker or no url")

	var list cp.WorkflowRunList
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs", &list))
	subjectLink := core.Link{Label: "org/repo#7", URL: "https://github.com/org/repo/issues/7", System: "github", Kind: core.LinkKindIssue}
	require.Equal(t, &subjectLink, d.WorkflowRun.SubjectLink)
	for _, v := range list.Items {
		if v.ID == "d/2" {
			require.Empty(t, v.Links, "unknown subject")
			require.Nil(t, v.SubjectLink, "unknown subject")
		} else {
			require.Len(t, v.Links, 1)
			require.Equal(t, &subjectLink, v.SubjectLink)
		}
	}

	var tree cp.WorkflowRunList
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs?tree=1", &tree))
	for _, v := range tree.Items {
		if v.ID != "d/1" {
			continue
		}
		require.Equal(t, &subjectLink, v.SubjectLink, "parent keeps its own subject link")
		require.Len(t, v.Children, 1)
		require.Equal(t, "org/repo#8", v.Children[0].SubjectLink.Label)
		require.Greater(t, len(v.Links), 1, "output and child links stay in links")
	}
}
