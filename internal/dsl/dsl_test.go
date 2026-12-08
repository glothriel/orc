package dsl_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/expr"
	"orc/internal/nodes"
	"orc/internal/store/memory"
)

func registry(t *testing.T) *core.Registry[core.NodeType] {
	t.Helper()
	reg := core.NewRegistry[core.NodeType]()
	for name, typ := range map[string]core.NodeType{
		"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(), "sleep": nodes.NewSleep(),
		"map": nodes.NewMap(memory.NewMaps(), memory.NewWorkflows()), "agent": nodes.NewAgent(nil),
		"check": nodes.NewCheck(), "git.sync-base": nodes.NewGitSyncBase(), "git.rebase": nodes.NewGitRebase(), "git.push": nodes.NewGitPush(),
		"github.pr": nodes.NewGitHubPR(nil, nil, nil, nil), "github.comment": nodes.NewGitHubComment(nil), "github.labels": nodes.NewGitHubLabels(nil),
		"github.merge": nodes.NewGitHubMerge(nil, nil, nil, nil), "github.close": nodes.NewGitHubClose(nil), "github.branch.delete": nodes.NewGitHubBranchDelete(nil), "jira.comment": nodes.NewJiraComment(nil),
		"repos.catalog": nodes.NewReposCatalog(nil, nil, nil),
	} {
		require.NoError(t, reg.Register(name, typ))
	}
	return reg
}

func loader(t *testing.T) *dsl.Loader {
	t.Helper()
	return dsl.NewLoader(registry(t), expr.New(0))
}

func strs(probs []core.Problem) []string {
	var out []string
	for _, p := range probs {
		out = append(out, p.String())
	}
	return out
}

func TestValidTestdata(t *testing.T) {
	defs, probs, err := loader(t).LoadDir("testdata/valid")
	require.NoError(t, err)
	require.Empty(t, strs(probs))
	names := make([]string, len(defs))
	for i, d := range defs {
		names[i] = d.Name
		require.Len(t, d.Hash, 64)
		require.NotEmpty(t, d.Files["lib/plan.js"])
		require.Equal(t, []string{"org/api", "org/web"}, d.Projects["ABC"])
		if d.Name == "parent" {
			require.Equal(t, "{{input.subject}}", d.Title)
		}
	}
	sort.Strings(names)
	require.Equal(t, []string{"child", "parent"}, names)
}

// TestInterruptedRoutes: every node leaving through a port has
// interrupted, routed by its on, else defaults.on, else unconnected (the
// workflow run ends); the interrupted route may lead back (cleanup to itself)
// without a cycle error, a workflow run takes it once.
func TestInterruptedRoutes(t *testing.T) {
	defs, probs, err := loader(t).LoadDir("testdata/valid")
	require.NoError(t, err)
	require.Empty(t, strs(probs))
	routes := map[string]string{}
	for _, d := range defs {
		for _, n := range d.Nodes {
			if target, ok := n.On[core.PortInterrupted]; ok {
				routes[d.Name+"."+n.ID] = target
			}
		}
	}
	require.Equal(t, map[string]string{
		"parent.plan": "cleanup", "parent.check": "cleanup", "parent.run": "cleanup", "parent.report": "cleanup",
		"parent.cleanup": "cleanup", "parent.merged": "done",
	}, routes, "child has no interrupted route; end nodes have none")
}

func TestEveryRuleHasAnInvalidCase(t *testing.T) {
	for rule := 1; rule <= 9; rule++ {
		files, err := filepath.Glob(fmt.Sprintf("testdata/invalid/rule%d-*.yaml", rule))
		require.NoError(t, err)
		require.NotEmpty(t, files, "rule %d", rule)
	}
}

func TestInvalidTestdata(t *testing.T) {
	l := loader(t)
	files, err := filepath.Glob("testdata/invalid/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".yaml")
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile(strings.TrimSuffix(f, ".yaml") + ".expected")
			require.NoError(t, err, "every invalid case needs an .expected file")
			_, probs, err := l.LoadFile(f)
			require.NoError(t, err)
			var wantLines []string
			if w := strings.TrimSpace(string(want)); w != "" {
				wantLines = strings.Split(w, "\n")
			}
			require.Equal(t, wantLines, strs(probs))
		})
	}
}

// TestCycleThroughTimerWait: a cycle through a timer-only wait needs no budget.
func TestCycleThroughTimerWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loop.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
name: loop
defaults:
  on: { failed: done }
nodes:
  a:
    type: script
    code: "return { port: 'next' }"
    on: { next: nap }
  nap:
    type: wait
    timeout: "{{ '1h' }}"
    on: { timeout: a }
  done: { type: end }
`), 0o600))
	_, probs, err := loader(t).LoadFile(path)
	require.NoError(t, err)
	require.Empty(t, strs(probs))
}

// TestCycleThroughSleep: a cycle through a sleep needs no budget.
func TestCycleThroughSleep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loop.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
name: loop
defaults:
  on: { failed: done }
nodes:
  a:
    type: script
    code: "return { port: 'next' }"
    on: { next: nap }
  nap:
    type: sleep
    duration: 1h
    on: { done: a }
  done: { type: end }
`), 0o600))
	_, probs, err := loader(t).LoadFile(path)
	require.NoError(t, err)
	require.Empty(t, strs(probs))
}
