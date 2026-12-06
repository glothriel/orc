//go:build integration

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	ghfake "orc/internal/integrations/github/fake"
)

// closeWatchedWorkflow waits for a merge and also for issue.closed; the
// interrupt on issue.closed wins over that wait.
const closeWatchedWorkflow = `version: 1
name: closewatched
input: { type: object, required: [n] }
interrupt:
  event:
    - { type: issue.closed, match: { author: humans } }
defaults: { on: { interrupted: goodbye } }
nodes:
  human:
    type: wait
    event:
      - { type: pr.merged, match: { pr: "org/api#{{input.n}}" } }
      - { type: issue.closed }
    on: { pr.merged: done, issue.closed: bad }
  goodbye: { type: end, status: failed }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestIssueClosedInterrupts: a person closes the issue while the workflow run
// waits; the workflow run is interrupted, not woken by the wait.
func TestIssueClosedInterrupts(t *testing.T) {
	f := newEventsFixtureWith(t, true, map[string]string{"closewatched.yaml": closeWatchedWorkflow})
	n := f.gh.AddIssue("org/api", "bug", "body")
	hook := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"org/api"},"issue":{"number":%d}}`, n)
	f.githubHook("issues", hook) // baseline
	code, out, errOut := f.orc("start", "--url", f.base, "--subject", fmt.Sprintf("github:org/api#%d", n), "--input", "n=1", "closewatched")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))
	sub := id + "/human/1"
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+sub+`'`)) == 1
	}, 30*time.Second, 50*time.Millisecond, "the wait subscribed")

	f.gh.CloseIssue("org/api", n, ghfake.User{Login: "carol"})
	f.githubHook("issues", strings.Replace(hook, "opened", "closed", 1))
	require.Eventually(t, func() bool { return f.workflowRun(t, id).Status == core.WorkflowRunInterrupted },
		30*time.Second, 50*time.Millisecond, "the workflow run ends interrupted")
	require.Equal(t, core.PortInterrupted, f.nodeRun(t, id, "human").Port)
	require.Equal(t, "goodbye", f.nodeRun(t, id, "goodbye").NodeID, "the interrupted route ran")
}
