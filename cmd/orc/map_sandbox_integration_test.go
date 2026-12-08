//go:build integration

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

const mapSandboxParentWorkflow = `version: 1
name: mapsb
input: { type: object, required: [n] }
nodes:
  fan:
    type: map
    items: "{{[{id: 'a'}, {id: 'b'}, {id: 'c'}]}}"
    key: "{{item.id}}"
    run: mapsbchild
    sandbox: %s
    with: { n: "{{input.n}}", id: "{{item.id}}" }
    on: { done: done, failed: bad, invalid: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

const mapSandboxChildWorkflow = `version: 1
name: mapsbchild
input: { type: object, required: [n, id] }
workspace: { repo: org/api, branch: "mapsb/{{input.id}}", from: main }
nodes:
  where:
    type: check
    cmd: "pwd >> %s; sleep 1"
    timeout: 1m
    on: { pass: done, fail: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// sandboxesOf runs a map of three children in one workflow run and returns
// the distinct sandbox IDs their commands ran in.
func sandboxesOf(t *testing.T, sandbox string) map[string]bool {
	t.Helper()
	record := filepath.Join(t.TempDir(), "pwd")
	f := newEventsFixtureWith(t, true, map[string]string{
		"mapsb.yaml":      fmt.Sprintf(mapSandboxParentWorkflow, sandbox),
		"mapsbchild.yaml": fmt.Sprintf(mapSandboxChildWorkflow, record),
	})
	code, out, errOut := f.orc("start", "--url", f.base, "--subject", "manual", "--input", "n=1", "mapsb")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))
	require.Eventually(t, func() bool { return len(f.workflowRuns("mapsb")) == 1 }, 30*time.Second, 50*time.Millisecond)
	require.Eventually(t, func() bool { return f.workflowRun(t, id).Status == core.WorkflowRunSuccess }, 90*time.Second, 100*time.Millisecond)

	data, err := os.ReadFile(record)
	require.NoError(t, err)
	lines := strings.Fields(string(data))
	require.Len(t, lines, 3)
	ids := map[string]bool{}
	for _, l := range lines {
		_, rest, ok := strings.Cut(l, "/sandboxes/")
		require.True(t, ok, l)
		ids[strings.SplitN(rest, "/", 2)[0]] = true
	}
	return ids
}

// TestMapSandboxParent: three children on `sandbox: parent` run in one
// sandbox, on `own` in one each.
func TestMapSandboxParent(t *testing.T) {
	require.Len(t, sandboxesOf(t, "parent"), 1)
}

func TestMapSandboxOwn(t *testing.T) {
	require.Len(t, sandboxesOf(t, "own"), 3)
}
