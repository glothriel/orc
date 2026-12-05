//go:build integration

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	durabledbos "orc/internal/durable/dbos"
	"orc/internal/engine"
	"orc/internal/expr"
	"orc/internal/nodes"
	"orc/internal/store/sqlite"
	sysmem "orc/internal/sys/memory"
)

// The restart test runs the engine on DBOS and SQLite in a helper process
// (this test binary re-executed), kills it with SIGKILL in the middle of
// a workflow run and resumes it in a new process. The final state must equal
// the state of a run without a kill.

const helperEnv = "ORC_RESTART_HELPER"

func restartDefinitions() []core.Definition {
	child := core.Definition{Name: "child", Hash: "hash-child", Version: 1, Nodes: []core.NodeSpec{
		{ID: "work", Type: "script", On: map[string]string{"ok": "done", "failed": "done"},
			Attrs: map[string]any{"code": `return { port: "ok", output: input.key + "!" }`}},
		{ID: "done", Type: "end", Attrs: map[string]any{}},
	}, Output: map[string]any{"v": "{{nodes.work.output}}"}}
	parent := core.Definition{Name: "parent", Hash: "hash-parent", Version: 1, Nodes: []core.NodeSpec{
		{ID: "prepare", Type: "script", On: map[string]string{"ok": "signal", "failed": "bad"},
			Attrs: map[string]any{"code": `return { port: "ok", vars: { tasks: [{ id: "a" }, { id: "b", deps: ["a"] }] } }`}},
		{ID: "signal", Type: "signal", On: map[string]string{"ok": "w"}, Attrs: map[string]any{}},
		{ID: "w", Type: "wait", On: map[string]string{"go": "fan"}, Attrs: map[string]any{"event": []any{map[string]any{"type": "go"}}}},
		{ID: "fan", Type: "map", On: map[string]string{"done": "done", "failed": "bad", "invalid": "bad"}, Attrs: map[string]any{
			"items": "{{vars.tasks}}", "key": "{{item.id}}", "needs": "{{item.deps}}", "run": "child",
			"with": map[string]any{"key": "{{item.id}}"},
		}},
		{ID: "done", Type: "end", Attrs: map[string]any{}},
		{ID: "bad", Type: "end", Attrs: map[string]any{"status": "failed"}},
	}, Output: map[string]any{"b": "{{nodes.fan.results.b.v}}"}}
	return []core.Definition{child, parent}
}

// signalNode prints READY to stdout once executed (in a step).
type signalNode struct{}

func (signalNode) Ports(core.NodeSpec) []string                                  { return []string{"ok"} }
func (signalNode) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }
func (signalNode) Execute(ctx context.Context, x core.ExecContext, _ core.NodeSpec) (core.Outcome, error) {
	err := x.Durable.Step(ctx, x.Prefix+"/signal", func(context.Context) (any, error) {
		fmt.Println("READY")
		return nil, nil
	}, nil)
	return core.Outcome{Port: "ok", Output: map[string]any{}}, err
}

// eventWaiter: subscribe step, Recv on event:<sub>, unsubscribe step.
type eventWaiter struct{}

func (eventWaiter) Wait(ctx context.Context, d core.Durable, req core.WaitRequest) (core.WaitResult, error) {
	noop := func(context.Context) (any, error) { return nil, nil }
	if err := d.Step(ctx, req.Prefix+"/subscribe", noop, nil); err != nil {
		return core.WaitResult{}, err
	}
	var ev core.Event
	if _, err := d.Recv(ctx, "event:"+req.SubscriptionID, 0, &ev); err != nil {
		return core.WaitResult{}, err
	}
	return core.WaitResult{Event: ev}, d.Step(ctx, req.Prefix+"/unsubscribe", noop, nil)
}

func (eventWaiter) Cancel(context.Context, string, string) error { return nil }

// TestRestartHelper is the helper process; it does nothing in a normal run.
func TestRestartHelper(t *testing.T) {
	mode := os.Getenv(helperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	if err := restartHelper(mode, os.Getenv("ORC_RESTART_DIR")); err != nil {
		fmt.Println("ERROR", err)
		os.Exit(2)
	}
	os.Exit(0)
}

func restartHelper(mode, dir string) error {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(dir, "orc.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	types := core.NewRegistry[core.NodeType]()
	for name, typ := range map[string]core.NodeType{
		"end": nodes.NewEnd(), "script": nodes.NewScript(), "wait": nodes.NewWait(),
		"map": nodes.NewMap(db.Maps(), db.Definitions()), "signal": signalNode{},
	} {
		if err := types.Register(name, typ); err != nil {
			return err
		}
	}
	eng := engine.New(engine.Deps{Types: types, Defs: db.Definitions(), WorkflowRuns: db.WorkflowRuns(), NodeRuns: db.NodeRuns(), Maps: db.Maps(),
		Eval: expr.New(0), Events: eventWaiter{}, Clock: clock})
	host, err := durabledbos.New(ctx, durabledbos.Config{DatabaseURL: "sqlite:" + filepath.Join(dir, "dbos.db")}, eng.RunWorkflowRun)
	if err != nil {
		return err
	}
	defer func() { _ = host.Close(ctx) }()
	if err := host.Launch(ctx); err != nil {
		return err
	}
	if mode == "start" || mode == "full" {
		for _, d := range restartDefinitions() {
			if err := db.Definitions().Put(ctx, d); err != nil {
				return err
			}
		}
		if err := host.Start(ctx, core.RunInput{WorkflowRunID: "p", DefinitionHash: "hash-parent"}); err != nil {
			return err
		}
	}
	if mode == "start" {
		select {} // killed by the test
	}
	if err := host.Send(ctx, "p", "event:p/w/1", core.Event{Type: "go"}); err != nil {
		return err
	}
	if err := host.Wait(ctx, "p"); err != nil {
		return err
	}
	for _, id := range []string{"p/fan/a", "p/fan/b"} {
		if err := host.Wait(ctx, id); err != nil {
			return err
		}
	}
	snap := map[string]any{}
	for _, id := range []string{"p", "p/fan/a", "p/fan/b"} {
		inst, err := db.WorkflowRuns().Get(ctx, id)
		if err != nil {
			return err
		}
		st, err := db.WorkflowRuns().State(ctx, id)
		if err != nil {
			return err
		}
		runs, err := db.NodeRuns().List(ctx, id)
		if err != nil {
			return err
		}
		snap[id] = map[string]any{"workflow_run": inst, "state": st, "runs": runs}
	}
	maps, err := db.Maps().List(ctx, "p")
	if err != nil {
		return err
	}
	snap["maps"] = maps
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	fmt.Println("SNAPSHOT " + string(b))
	return nil
}

func helper(t *testing.T, mode, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestartHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), helperEnv+"="+mode, "ORC_RESTART_DIR="+dir)
	cmd.Stderr = os.Stderr
	return cmd
}

func snapshotOf(t *testing.T, out []byte) string {
	t.Helper()
	for _, line := range strings.Split(string(out), "\n") {
		if s, ok := strings.CutPrefix(line, "SNAPSHOT "); ok {
			return s
		}
	}
	t.Fatalf("no snapshot in output:\n%s", out)
	return ""
}

func TestKillAndRestart(t *testing.T) {
	clean := t.TempDir()
	out, err := helper(t, "full", clean).Output()
	require.NoError(t, err, string(out))
	want := snapshotOf(t, out)
	require.Contains(t, want, `"b":"b!"`)

	dir := t.TempDir()
	cmd := helper(t, "start", dir)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	sc := bufio.NewScanner(stdout)
	ready := false
	for sc.Scan() {
		if sc.Text() == "READY" {
			ready = true
			break
		}
	}
	require.True(t, ready, "helper never reached the signal node")
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait()

	out, err = helper(t, "resume", dir).Output()
	require.NoError(t, err, string(out))
	require.JSONEq(t, want, snapshotOf(t, out))
}
