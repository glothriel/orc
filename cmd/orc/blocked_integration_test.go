//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	ghfake "orc/internal/integrations/github/fake"
)

// escalateWorkflow runs one stuck child.
const escalateWorkflow = `version: 1
name: escalate
input: { type: object, required: [n] }
nodes:
  fan:
    type: map
    items: "{{[{id: 'a'}]}}"
    key: "{{item.id}}"
    run: stuck
    with: { n: "{{input.n}}" }
    on: { done: done, failed: bad, invalid: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// stuckWorkflow comments on a pull request that does not exist until its
// budget runs out, then waits for the resume label; the label sends it to
// a long check.
const stuckWorkflow = `version: 1
name: stuck
input: { type: object, required: [n] }
budgets: { tries: { max: 1 } }
workspace: { repo: org/api, branch: "stuck/{{input.n}}", from: main }
nodes:
  build:
    type: github.comment
    target: "org/api#999"
    body: hello
    budget: tries
    on: { done: done, failed: build, exhausted: human }
  human:
    type: wait
    event:
      - { type: github.issue_label_added, match: { issue: "org/api#{{input.n}}", label: "orc:resume" } }
    on: { github.issue_label_added: park }
  park:
    type: shell
    cmd: "sleep 120"
    timeout: 5m
    on: { pass: done, fail: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestBlockedChildBubblesAndResumes: a child exhausts its budget and
// escalates to a wait; the child and its parent are blocked with the
// child's reason and the path, waiting for the resume label; the label
// puts both back to working.
func TestBlockedChildBubblesAndResumes(t *testing.T) {
	f := newEventsFixtureWith(t, true, map[string]string{"escalate.yaml": escalateWorkflow, "stuck.yaml": stuckWorkflow})
	n := f.gh.AddIssue("org/api", "stuck", "please resume")
	code, out, errOut := f.orc("start", "--url", f.base, "--subject", "manual", "--input", fmt.Sprintf("n=%d", n), "escalate")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))

	attention := func(id string) cp.WorkflowRunDetail {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.base+"/api/workflow-runs/"+strings.ReplaceAll(id, "/", "%2F"), nil)
		require.NoError(t, err)
		req.SetBasicAuth("admin", "pw")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var d cp.WorkflowRunDetail
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&d))
		return d
	}
	var parent cp.WorkflowRunDetail
	require.Eventually(t, func() bool { return len(f.workflowRuns("escalate")) == 1 }, 30*time.Second, 50*time.Millisecond)
	require.Eventually(t, func() bool {
		parent = attention(id)
		return parent.WorkflowRun.Attention != nil && parent.WorkflowRun.Attention.State == cp.AttentionBlocked
	}, 60*time.Second, 100*time.Millisecond, "the parent is blocked by its child")

	child := id + "/fan/a"
	a := parent.WorkflowRun.Attention
	require.Contains(t, a.Reason, "build#")
	require.Contains(t, a.Reason, "exhausted budget tries (max 1)")
	require.Equal(t, "human", a.Node)
	require.Equal(t, []cp.PathStep{{WorkflowRun: child, Node: "fan", Key: "a"}}, a.Path)
	require.Equal(t, []string{fmt.Sprintf(`github.issue_label_added {"issue":"org/api#%d","label":"orc:resume"}`, n)}, a.WaitingFor)
	require.False(t, a.Since.IsZero())
	require.Len(t, parent.Maps, 1)
	require.Equal(t, cp.AttentionBlocked, parent.Maps[0].Items[0].Attention.State)
	require.Empty(t, parent.Maps[0].Items[0].Attention.Path)
	own := attention(child).WorkflowRun.Attention
	require.Equal(t, cp.AttentionBlocked, own.State)
	require.Equal(t, a.Reason, own.Reason)

	hook := fmt.Sprintf(`{"action":"labeled","repository":{"full_name":"org/api"},"issue":{"number":%d}}`, n)
	f.githubHook("issues", hook) // first read: baseline
	f.gh.AddLabel("org/api", n, ghfake.User{Login: "alice"}, "orc:resume")
	f.githubHook("issues", hook)
	require.Eventually(t, func() bool {
		p, c := attention(id).WorkflowRun.Attention, attention(child).WorkflowRun.Attention
		return p != nil && c != nil && p.State == cp.AttentionWorking && c.State == cp.AttentionWorking
	}, 60*time.Second, 100*time.Millisecond, "the resume label puts both back to working")
	require.Equal(t, core.WorkflowRunRunning, f.workflowRun(t, id).Status)
	require.Eventually(t, func() bool {
		a := attention(child).WorkflowRun.Attention
		return a != nil && a.Node == "park"
	}, 60*time.Second, 100*time.Millisecond, "the child moves on to park")
}
