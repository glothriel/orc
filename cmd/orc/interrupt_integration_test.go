//go:build integration

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// interruptibleWorkflow waits for the merge of a pull request; an
// interrupt (defaults.on) comments on it and ends.
const interruptibleWorkflow = `version: 1
name: interruptible
input: { type: object, required: [n] }
defaults: { on: { interrupted: goodbye } }
nodes:
  human:
    type: wait
    event:
      - { type: github.pr_merged, match: { pr: "org/api#{{input.n}}" } }
    on: { github.pr_merged: done }
  goodbye:
    type: github.comment
    target: "org/api#{{input.n}}"
    body: Interrupted while waiting
    on: { done: done, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestInterruptWaiting: a workflow run waiting for a merge is interrupted
// with orc interrupt: the wait is cut short (unsubscribed), the handler
// comments on the pull request and the workflow run ends interrupted. An
// interrupt of the ended workflow run is a conflict.
func TestInterruptWaiting(t *testing.T) {
	f := newEventsFixture(t, true)
	n := f.gh.AddPR("org/api", "feature/x", "main", "work")
	code, out, errOut := f.orc("start", "--url", f.base, "--subject", "manual", "--input", fmt.Sprintf("n=%d", n), "interruptible")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))
	sub := id + "/human/1"
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+sub+`'`)) == 1
	}, 30*time.Second, 50*time.Millisecond, "the wait subscribed")

	code, out, errOut = f.orc("interrupt", "--url", f.base, id)
	require.Equal(t, 0, code, errOut)
	require.True(t, strings.HasSuffix(out, " "+id+"\n"), out)
	require.Eventually(t, func() bool { return f.workflowRun(t, id).Status == core.WorkflowRunInterrupted },
		30*time.Second, 50*time.Millisecond, "the workflow run ends interrupted")
	require.Equal(t, core.PortInterrupted, f.nodeRun(t, id, "human").Port)
	require.Equal(t, "done", f.nodeRun(t, id, "goodbye").Port)
	require.Len(t, f.gh.Comments("org/api", n), 1)
	require.Contains(t, f.gh.Comments("org/api", n)[0], "Interrupted while waiting")
	require.Empty(t, sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE workflow_run_id = '`+id+`'`))

	code, _, errOut = f.orc("interrupt", "--url", f.base, id)
	require.Equal(t, 1, code)
	require.Contains(t, errOut, "409 Conflict")
}
