package js

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/dsl"
	"orc/internal/expr"
	"orc/internal/nodes"
	"orc/internal/wftest"
)

type deployType struct{ ran *atomic.Int32 }

func (deployType) Ports(core.NodeSpec) []string { return []string{"ok", "failed"} }

func (deployType) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }

func (d deployType) Execute(context.Context, core.ExecContext, core.NodeSpec) (core.Outcome, error) {
	d.ran.Add(1)
	return core.Outcome{Port: "ok"}, nil
}

type stubContract struct{}

func (stubContract) Render([]string) (string, error) { return "CONTRACT", nil }

func testTypes(ran *atomic.Int32) wftest.TypesFactory {
	return func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
		reg := core.NewRegistry[core.NodeType]()
		for name, typ := range map[string]core.NodeType{
			"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(), "map": nodes.NewMap(maps, defs), "async": nodes.NewAsync(defs, reg),
			"shell": nodes.NewShell(), "deploy": deployType{ran}, "agent": nodes.NewAgent(stubContract{}, ""),
		} {
			if err := reg.Register(name, typ); err != nil {
				return nil, err
			}
		}
		return reg, nil
	}
}

func runBound(t *testing.T, ran *atomic.Int32, files ...string) map[string]Result {
	t.Helper()
	root, err := filepath.Abs("testdata/wf")
	require.NoError(t, err)
	types, err := testTypes(ran)(nil, nil)
	require.NoError(t, err)
	r, err := NewRuntime(root, Config{
		Loader: dsl.NewLoader(types, expr.New(0)), Types: testTypes(ran),
		Paths: []string{"testdata/wf/flows", "testdata/wf/broken"},
	}, Options{})
	require.NoError(t, err)
	var abs []string
	for _, f := range files {
		abs = append(abs, filepath.Join(root, f))
	}
	out := map[string]Result{}
	for _, res := range r.Run(abs) {
		out[res.Name] = res
	}
	return out
}

func TestBindingsHappyPaths(t *testing.T) {
	var ran atomic.Int32
	res := runBound(t, &ran, "ok.test.js", "clock.test.js")
	for name, r := range res {
		require.True(t, r.Passed(), "%s: %s (line %d)", name, r.Err, r.Line)
	}
	require.Len(t, res, 6)
	require.Zero(t, ran.Load())
}

func TestBindingsUnhappyPaths(t *testing.T) {
	for file, want := range map[string]string{
		"unfaked.test.js": "no fake for node deploy (deploy)",
		"stall.test.js":   "stalled at node wait #1 waiting for go",
		"port.test.js":    "nope",
		"steps.test.js":   "step limit",
		"invalid.test.js": "bad.yaml:",
	} {
		res := runBound(t, &atomic.Int32{}, file)
		require.Len(t, res, 1, file)
		for _, r := range res {
			require.False(t, r.Passed(), file)
			require.Contains(t, r.Err, want, file)
		}
	}
	res := runBound(t, &atomic.Int32{}, "errors.test.js")
	require.Contains(t, res["unknown workflow"].Err, `unknown workflow "nope"`)
	require.Contains(t, res["unknown workflow"].Err, "flow")
	require.Contains(t, res["bad fake"].Err, "not a fake")
	require.Contains(t, res["behavior throws"].Err, "oops")
	require.Contains(t, res["no run before advance"].Err, "has not called runWorkflow")
	require.True(t, res["session isolated"].Passed(), res["session isolated"].Err)
	require.Positive(t, res["unknown workflow"].Line)
	require.True(t, strings.Contains(res["behavior throws"].Err, "deploy"))
}

func TestClockAdvanceDurations(t *testing.T) {
	res := runBound(t, &atomic.Int32{}, "duration.test.js")
	for _, name := range []string{"14d fires", "compound and ms", "zero"} {
		require.True(t, res[name].Passed(), "%s: %s", name, res[name].Err)
	}
	for _, name := range []string{"negative string", "negative number", "week", "garbage"} {
		require.False(t, res[name].Passed(), name)
		require.Contains(t, res[name].Err, "t.clock.advance: invalid duration", name)
	}
}
