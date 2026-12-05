//go:build integration

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	ghfake "orc/internal/integrations/github/fake"
)

// stagesDefinition moves an issue through two stage labels: each node
// removes every stage:* label and adds its own.
const stagesDefinition = `version: 1
name: stages
output: { labels: "{{nodes.second.labels}}" }
nodes:
  first:
    type: github.labels
    issue: "org/api#1"
    remove: "stage:*"
    add: "stage:plan"
    on: { done: second, failed: bad }
  second:
    type: github.labels
    issue: "org/api#1"
    remove: "stage:*"
    add: ["stage:build"]
    on: { done: done, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestStageLabels: a definition with two github.labels nodes runs to the
// end on the fake GitHub; the issue keeps only the second stage label and
// its unrelated labels.
func TestStageLabels(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, true)
	n := f.gh.AddIssue("org/api", "Work", "body")
	require.Equal(t, 1, n)
	for _, l := range []string{"bug", "stage:old"} {
		f.gh.AddLabel("org/api", n, ghfake.User{Login: "alice"}, l)
	}

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "start", "--url", f.base, "--subject", "github:org/api#1", "stages"}, &out, &errOut), errOut.String())
	id := strings.TrimSpace(strings.TrimPrefix(out.String(), "started "))
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, f.sys.host.Wait(wctx, id))
	inst, err := f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)

	is, ok := f.gh.Issue("org/api", n)
	require.True(t, ok)
	require.ElementsMatch(t, []string{"bug", "stage:build"}, is.Labels)
	require.ElementsMatch(t, []any{"bug", "stage:build"}, inst.Output["labels"])
}
