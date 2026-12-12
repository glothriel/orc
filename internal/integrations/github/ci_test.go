package github

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestAggregateCI(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	run := func(id, wf int64, name, status, conclusion string, at time.Duration) workflowRun {
		return workflowRun{ID: id, WorkflowID: wf, Name: name, RunAttempt: 1, Status: status, Conclusion: conclusion,
			HTMLURL: "u" + name, CreatedAt: t0.Add(at)}
	}
	for _, tc := range []struct {
		name   string
		runs   []workflowRun
		state  string
		failed []ciRun
	}{
		{"no runs", nil, "none", []ciRun{}},
		{"all passed", []workflowRun{run(1, 1, "test", "completed", "success", 0), run(2, 2, "lint", "completed", "skipped", 0)}, "success", []ciRun{}},
		{"not failures", []workflowRun{
			run(1, 1, "a", "completed", "cancelled", 0), run(2, 2, "b", "completed", "neutral", 0),
			run(3, 3, "c", "completed", "action_required", 0), run(4, 4, "d", "completed", "stale", 0),
		}, "success", []ciRun{}},
		{"one in progress", []workflowRun{run(1, 1, "test", "completed", "failure", 0), run(2, 2, "lint", "in_progress", "", 0)}, "pending", []ciRun{}},
		{"failures sorted by workflow", []workflowRun{
			run(1, 1, "test", "completed", "failure", 0), run(2, 2, "build", "completed", "timed_out", 0),
			run(3, 3, "deploy", "completed", "startup_failure", 0), run(4, 4, "lint", "completed", "success", 0),
		}, "failure", []ciRun{
			{Workflow: "build", Conclusion: "timed_out", URL: "ubuild"},
			{Workflow: "deploy", Conclusion: "startup_failure", URL: "udeploy"},
			{Workflow: "test", Conclusion: "failure", URL: "utest"},
		}},
		{"latest run of a workflow wins", []workflowRun{
			run(9, 1, "test", "completed", "failure", 0), run(5, 1, "test", "completed", "success", time.Minute),
		}, "success", []ciRun{}},
		{"same time: greatest id wins", []workflowRun{
			run(5, 1, "test", "completed", "success", 0), run(6, 1, "test", "completed", "failure", 0),
		}, "failure", []ciRun{{Workflow: "test", Conclusion: "failure", URL: "utest"}}},
		{"a newer pending run hides an older failure", []workflowRun{
			run(1, 1, "test", "completed", "failure", 0), run(2, 1, "test", "queued", "", time.Minute),
		}, "pending", []ciRun{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := aggregateCI("abc", tc.runs)
			require.Equal(t, ci{SHA: "abc", State: tc.state, Failed: tc.failed}, got)
		})
	}
}

func TestDiffCI(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ref := core.EntityRef{Source: SourceName, Kind: KindPR, ID: "org/api#1"}
	failed := []ciRun{{Workflow: "test", Conclusion: "failure", URL: "u"}}
	// snap is the snapshot at minute at; a nil c is one stored before CI
	// was recorded.
	snap := func(t *testing.T, c *ci, at int) core.EntitySnapshot {
		t.Helper()
		st := prState{Repo: "org/api", Number: 1, State: "open", Labels: []string{}, Reviews: []rev{}, Comments: []comment{}}
		if c != nil {
			st.CI = *c
		}
		data, err := toMap(st)
		require.NoError(t, err)
		if c == nil {
			delete(data, "ci")
		}
		return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: t0.Add(time.Duration(at) * time.Minute)}
	}
	state := func(sha, s string) *ci {
		c := ci{SHA: sha, State: s, Failed: []ciRun{}}
		if s == ciFailure {
			c.Failed = failed
		}
		return &c
	}
	d := NewDiffer("my-bot")
	for _, tc := range []struct {
		name string
		seq  []*ci // the first one is the first read
		want []string
	}{
		{"first read of failure emits", []*ci{state("a", ciFailure)}, []string{EventCIFailed}},
		{"first read of success is a baseline", []*ci{state("a", ciSuccess)}, nil},
		{"first read of pending is a baseline", []*ci{state("a", ciPending)}, nil},
		{"re-read of the failed head emits once", []*ci{state("a", ciFailure), state("a", ciFailure)}, []string{EventCIFailed}},
		{"snapshot without ci is a baseline", []*ci{nil, state("a", ciFailure)}, nil},
		{"pending to failure", []*ci{state("a", ciPending), state("a", ciFailure)}, []string{EventCIFailed}},
		{"pending to success", []*ci{state("a", ciPending), state("a", ciSuccess)}, []string{EventCIPassed}},
		{"failure again on the same sha", []*ci{state("a", ciPending), state("a", ciFailure), state("a", ciFailure)}, []string{EventCIFailed}},
		{"failure on a new sha", []*ci{state("a", ciFailure), state("b", ciFailure)}, []string{EventCIFailed, EventCIFailed}},
		{"success on a new sha", []*ci{state("a", ciSuccess), state("b", ciSuccess)}, []string{EventCIPassed}},
		{"failure, success, failure", []*ci{state("a", ciPending), state("a", ciFailure), state("a", ciSuccess), state("a", ciFailure)},
			[]string{EventCIFailed, EventCIPassed, EventCIFailed}},
		{"none and pending raise nothing", []*ci{state("a", ciSuccess), state("b", ciNone), state("c", ciPending), state("c", ciPending)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prev *core.EntitySnapshot
			var got []string
			keys := map[string]bool{}
			for i, c := range tc.seq {
				cur := snap(t, c, i)
				evs, err := d.Diff(prev, cur)
				require.NoError(t, err)
				for _, ev := range evs {
					got = append(got, ev.Type)
					require.True(t, ev.Actor.Bot, "CI is a bot")
					require.False(t, keys[ev.DedupeKey], "dedupe keys differ")
					keys[ev.DedupeKey] = true
					want := "github:org/api#1:" + ev.Type + ":" + c.SHA
					if prev != nil {
						want += "@" + cur.TakenAt.Format(time.RFC3339Nano)
					}
					require.Equal(t, want, ev.DedupeKey)
				}
				prev = &cur
			}
			require.Equal(t, tc.want, got)
		})
	}

	for _, st := range []string{"closed", "merged"} {
		s := snap(t, state("a", ciFailure), 0)
		s.Data["state"] = "closed"
		s.Data["merged"] = st == "merged"
		evs, err := d.Diff(nil, s)
		require.NoError(t, err)
		require.Empty(t, evs, st+" pull request on the first read")
	}

	evs, err := d.Diff(new(snap(t, state("a", ciPending), 0)), snap(t, state("a", ciFailure), 1))
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, map[string]any{"repo": "org/api", "number": 1, "pr": "org/api#1", "sha": "a",
		"failed": []any{map[string]any{"workflow": "test", "conclusion": "failure", "url": "u"}}}, evs[0].Data)
	evs, err = d.Diff(new(snap(t, state("a", ciFailure), 0)), snap(t, state("a", ciSuccess), 1))
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, map[string]any{"repo": "org/api", "number": 1, "pr": "org/api#1", "sha": "a"}, evs[0].Data)
}
