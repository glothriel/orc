//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	ghfake "orc/internal/integrations/github/fake"
	"orc/internal/worker/workspace"
)

// parkedWorkflow works in a worktree on a worker, then waits for the
// merge of a pull request.
const parkedWorkflow = `version: 1
name: parked
input: { type: object, required: [n] }
workspace: { repo: org/api, branch: "parked/{{input.n}}", from: main }
nodes:
  touch:
    type: shell
    cmd: "true"
    on: { pass: human, fail: bad, failed: bad }
  human:
    type: wait
    event:
      - { type: github.pr_merged, match: { pr: "org/api#{{input.n}}" } }
    on: { github.pr_merged: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

// fanoutWorkflow runs slow children in parallel, each with a long check
// running on the worker.
const fanoutWorkflow = `version: 1
name: fanout
nodes:
  fan:
    type: map
    items: "{{[{id: 'a'}, {id: 'b'}]}}"
    key: "{{item.id}}"
    run: slow
    with: { key: "{{item.id}}" }
    on: { done: done, failed: bad, invalid: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

const slowWorkflow = `version: 1
name: slow
input: { type: object, required: [key] }
workspace: { repo: org/api, branch: "slow/{{input.key}}", from: main }
nodes:
  work:
    type: shell
    cmd: "sleep 120"
    timeout: 5m
    on: { pass: done, fail: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// dir is the directory of the fixture's configs (orc.yaml, worker.yaml,
// worker-root).
func (f *eventsFixture) dir() string { return filepath.Dir(filepath.Dir(f.orcDB)) }

// restart stops the CP and the worker and starts them again on the same data.
func (f *eventsFixture) restart(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	f.sys.close()
	cpCfg, err := loadCPConfig(filepath.Join(f.dir(), "orc.yaml"))
	require.NoError(t, err)
	workerCfg, err := loadWorkerConfig(filepath.Join(f.dir(), "worker.yaml"))
	require.NoError(t, err)
	s, err := newSystem(ctx, cpCfg, workerCfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(s.close)
	require.NoError(t, s.launch(ctx))
	f.sys = s
}

func (f *eventsFixture) orc(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(append([]string{"orc"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func (f *eventsFixture) workflowRun(t *testing.T, id string) core.WorkflowRun {
	t.Helper()
	inst, err := f.sys.db.WorkflowRuns().Get(context.Background(), id)
	require.NoError(t, err)
	return inst
}

func (f *eventsFixture) nodeRun(t *testing.T, id, node string) core.NodeRun {
	t.Helper()
	runs, err := f.sys.db.NodeRuns().List(context.Background(), id)
	require.NoError(t, err)
	for _, r := range runs {
		if r.NodeID == node {
			return r
		}
	}
	t.Fatalf("no run of %s in %s", node, id)
	return core.NodeRun{}
}

// worktreeDir is where a workflow run's worktrees are: in its sandbox
// (host driver).
func worktreeDir(f *eventsFixture, id string) string {
	return filepath.Join(f.dir(), "worker-root", "sandboxes", core.WorkflowRunSandboxID(id), "work", workspace.RunDir(id))
}

// TestTerminateWaiting: a workflow run waiting for a merge is terminated
// with orc terminate: it ends terminated, its wait no longer subscribes,
// its worktree is released, the merge does not wake it, and it stays
// terminated after a restart. A second terminate is a conflict.
func TestTerminateWaiting(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, true)
	n := f.gh.AddPR("org/api", "feature/x", "main", "work")
	prHook := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"org/api"},"pull_request":{"number":%d}}`, n)
	f.githubHook("pull_request", prHook) // first read: baseline

	code, out, errOut := f.orc("start", "--url", f.base, "--subject", "manual", "--input", fmt.Sprintf("n=%d", n), "parked")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))
	sub := fmt.Sprintf("%s/human/1", id)
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+sub+`'`)) == 1
	}, 30*time.Second, 50*time.Millisecond, "the wait subscribed")
	require.DirExists(t, worktreeDir(f, id))

	code, out, errOut = f.orc("terminate", "--url", f.base, id)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "terminated "+id+"\n", out)
	require.Equal(t, core.WorkflowRunTerminated, f.workflowRun(t, id).Status)
	require.Equal(t, core.NodeRunTerminated, f.nodeRun(t, id, "human").Status)
	require.Empty(t, sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE workflow_run_id = '`+id+`'`))
	require.Eventually(t, func() bool { _, err := os.Stat(worktreeDir(f, id)); return os.IsNotExist(err) },
		30*time.Second, 50*time.Millisecond, "workspace.release reached the worker")

	code, _, errOut = f.orc("terminate", "--url", f.base, id)
	require.Equal(t, 1, code)
	require.Contains(t, errOut, "409 Conflict")
	code, _, errOut = f.orc("terminate", "--url", f.base, "parked/nope")
	require.Equal(t, 1, code)
	require.Contains(t, errOut, "404 Not Found")

	// the event the wait was waiting for wakes nothing
	f.gh.MergePR("org/api", n, ghfake.User{Login: "carol"})
	f.githubHook("pull_request", prHook)
	require.Len(t, sqliteQuery(t, f.orcDB, `SELECT dedupe_key FROM inbox WHERE dedupe_key LIKE '%github.pr_merged%'`), 1)
	st, err := f.sys.db.WorkflowRuns().State(ctx, id)
	require.NoError(t, err)
	require.Empty(t, st.Consumed)

	f.restart(t)
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	require.Error(t, f.sys.host.Wait(wctx, id), "the workflow is cancelled, not recovered")
	require.Equal(t, core.WorkflowRunTerminated, f.workflowRun(t, id).Status)
	runs, err := f.sys.db.NodeRuns().List(ctx, id)
	require.NoError(t, err)
	require.Len(t, runs, 2, "nothing ran after the restart")
	st, err = f.sys.db.WorkflowRuns().State(ctx, id)
	require.NoError(t, err)
	require.Empty(t, st.Consumed)
}

// TestTerminateMapParent: a parent whose map children run long checks on
// the worker is terminated through the API: the children are terminated
// too, their jobs are finished and stopped on the worker, their worktrees
// are released and the parent's map items record their ends (failed).
func TestTerminateMapParent(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, true)
	code, out, errOut := f.orc("start", "--url", f.base, "fanout")
	require.Equal(t, 0, code, errOut)
	id := strings.TrimSpace(strings.TrimPrefix(out, "started "))
	children := []string{id + "/fan/a", id + "/fan/b"}
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM jobs WHERE finished = 0`)) == 2
	}, 30*time.Second, 50*time.Millisecond, "both children run their check")
	// Both waits are needed: the jobs show that the children started, which a
	// `running` item no longer does (the scheduler stores the item before it
	// starts the child); the items show that the expansion records both
	// children, so the terminate does not race with the scheduler.
	require.Eventually(t, func() bool {
		exp, err := f.sys.db.Maps().Get(ctx, id, "fan")
		if err != nil || len(exp.Items) != 2 {
			return false
		}
		for _, it := range exp.Items {
			if it.Status != core.MapItemRunning {
				return false
			}
		}
		return true
	}, 30*time.Second, 50*time.Millisecond, "both items of the fan map are running in the stored expansion")

	start := time.Now()
	code, out, errOut = f.orc("terminate", "--url", f.base, id)
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "terminated "+id+"\n", out)
	require.Equal(t, core.WorkflowRunTerminated, f.workflowRun(t, id).Status)
	require.Equal(t, core.NodeRunTerminated, f.nodeRun(t, id, "fan").Status)
	for _, c := range children {
		require.Equal(t, core.WorkflowRunTerminated, f.workflowRun(t, c).Status, c)
		require.Equal(t, core.NodeRunTerminated, f.nodeRun(t, c, "work").Status, c)
		job, err := f.sys.db.Jobs().Get(ctx, c+"/work/1")
		require.NoError(t, err)
		require.NotNil(t, job.Result, "the job is finished")
		require.Equal(t, core.JobError, job.Result.Status)
	}
	require.Empty(t, sqliteQuery(t, f.orcDB, `SELECT id FROM jobs WHERE finished = 0`))
	exp, err := f.sys.db.Maps().Get(ctx, id, "fan")
	require.NoError(t, err)
	for _, it := range exp.Items {
		require.Equal(t, core.MapItemFailed, it.Status, "the item of the terminated child %s", it.Key)
	}
	for _, c := range children {
		cached := filepath.Join(f.dir(), "worker-root", "results", strings.ReplaceAll(c+"/work/1", "/", "__")+".json")
		require.Eventually(t, func() bool { _, err := os.Stat(cached); return err == nil },
			30*time.Second, 50*time.Millisecond, "the worker stopped the check of %s", c)
		require.Eventually(t, func() bool { _, err := os.Stat(worktreeDir(f, c)); return os.IsNotExist(err) },
			30*time.Second, 50*time.Millisecond, "workspace.release of %s", c)
	}
	require.Less(t, time.Since(start), 60*time.Second, "the checks (sleep 120) did not run to their end")
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	require.Error(t, f.sys.host.Wait(wctx, children[0]), "cancelled")
}
