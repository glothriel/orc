package engine_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
)

// prEvent is a human event on the pull request pr.
func prEvent(typ, key, pr string, at time.Time) core.Event {
	ev := humanEvent(typ, key, at)
	ev.Data = map[string]any{"pr": pr}
	return ev
}

// TestWaitSeesEventsSinceItsLastNodeRun reproduces do-task's CI loop: the
// wait takes a CI failure, the workflow run fixes it for minutes and goes
// through several nodes before the same wait runs again; a review comment
// posted during the fix is older than the node before the wait and is
// still taken.
func TestWaitSeesEventsSinceItsLastNodeRun(t *testing.T) {
	h := newEventsHarness(t)
	require.NoError(t, h.types.Register("fix", actNode{fn: func() {
		h.clock.Advance(time.Minute)
		h.observe(humanEvent("github.pr_comment_added", "c1", h.clock.Now()))
		h.clock.Advance(10 * time.Minute)
	}}))
	h.tick(5 * time.Minute)
	h.put(def("d",
		waitFor("wait-review", map[string]string{"github.pr_ci_failed": "fix-ci", "github.pr_comment_added": "done"}, "github.pr_ci_failed", "github.pr_comment_added"),
		n("fix-ci", "fix", on("done", "push"), nil),
		n("push", "tick", on("done", "reply"), nil),
		n("reply", "tick", on("done", "wait-review"), nil),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_ci_failed", "ci", h.clock.Now()))
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	require.Equal(t, "github.pr_comment_added", st.Ports["wait-review"], "the comment posted during fix-ci is lost")
	require.Equal(t, []string{"ci", "c1"}, st.Consumed)
}

// TestFirstNodeRunIgnoresEventsBeforePreviousNode: the first node run of a wait
// accepts events since the previous node started, not what came during
// earlier nodes (demo's merged after a long map: an unrelated merge during
// the tasks does not end the workflow run).
func TestFirstNodeRunIgnoresEventsBeforePreviousNode(t *testing.T) {
	h := newEventsHarness(t)
	require.NoError(t, h.types.Register("tasks", actNode{fn: func() {
		h.clock.Advance(time.Minute)
		h.observe(humanEvent("github.pr_merged", "unrelated", h.clock.Now()))
		h.clock.Advance(time.Hour)
	}}))
	h.tick(time.Minute)
	h.put(def("d",
		n("tasks", "tasks", on("done", "summary"), nil),
		n("summary", "tick", on("done", "merged"), nil),
		waitFor("merged", map[string]string{"github.pr_merged": "done"}, "github.pr_merged"),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status, "the first number took a merge from before the previous node")

	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_merged", "merge", h.clock.Now()))
	inst = h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"merge"}, h.state("i").Consumed)
}

// TestWaitWindowIsPerNode: the first node run of a wait node does not
// inherit another wait's window: a comment posted while the workflow run
// worked after an earlier wait (the questions' answer wait) is not taken
// by a different wait whose first node run starts later.
func TestWaitWindowIsPerNode(t *testing.T) {
	h := newEventsHarness(t)
	require.NoError(t, h.types.Register("intent", actNode{fn: func() {
		h.clock.Advance(time.Minute)
		h.observe(humanEvent("github.pr_review_submitted", "early", h.clock.Now()))
		h.clock.Advance(10 * time.Minute)
	}}))
	h.tick(time.Minute)
	h.put(def("d",
		waitFor("w1", map[string]string{"github.pr_comment_added": "intent"}, "github.pr_comment_added"),
		n("intent", "intent", on("done", "ask"), nil),
		n("ask", "tick", on("done", "w2"), nil),
		waitFor("w2", map[string]string{"github.pr_review_submitted": "done"}, "github.pr_review_submitted"),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_comment_added", "c1", h.clock.Now()))
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status, "w2 took a review from before the previous node (w1's window)")

	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_review_submitted", "late", h.clock.Now()))
	inst = h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"c1", "late"}, h.state("i").Consumed)
}

// TestWaitIgnoresEventsBeforeItsLastNodeRunEnded: an event that came while
// the wait's previous node run waited, which that node run did not accept (it
// waited for another pull request), is not taken by the next node run,
// whether the previous one ended with an event or a timeout.
func TestWaitIgnoresEventsBeforeItsLastNodeRunEnded(t *testing.T) {
	for _, ending := range []string{"event", "timeout"} {
		t.Run(ending, func(t *testing.T) {
			h := newEventsHarness(t)
			w := n("w", "wait", on("github.pr_comment_added", "next", "timeout", "next"), map[string]any{
				"event":   []any{map[string]any{"type": "github.pr_comment_added", "match": map[string]any{"pr": "{{vars.pr}}"}}},
				"timeout": "1h"})
			d := def("d",
				w,
				script("next", "return vars.pr === 'org/api#2' ? { port: 'done' } : { port: 'again', vars: { pr: 'org/api#2' } }",
					map[string]string{"again": "w", "done": "done"}),
				end("done"))
			d.Vars = map[string]any{"pr": "org/api#1"}
			h.put(d)
			h.start("i", "d", nil)
			h.idle()
			h.clock.Advance(time.Second)
			h.observe(prEvent("github.pr_comment_added", "old", "org/api#2", h.clock.Now()))
			h.idle()
			if ending == "event" {
				h.clock.Advance(time.Second)
				h.observe(prEvent("github.pr_comment_added", "c1", "org/api#1", h.clock.Now()))
			} else {
				h.clock.Advance(time.Hour)
			}
			h.idle()
			st := h.state("i")
			require.Equal(t, "again", st.Ports["next"], "w waits again for org/api#2")
			inst, err := h.inst.Get(h.ctx, "i")
			require.NoError(t, err)
			require.Equal(t, core.WorkflowRunRunning, inst.Status, "w took the comment that came before its previous number ended")
			require.Empty(t, st.Pending)

			h.clock.Advance(time.Second)
			h.observe(prEvent("github.pr_comment_added", "new", "org/api#2", h.clock.Now()))
			inst = h.wait("i")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			require.Equal(t, "new", h.state("i").Outputs["w"]["dedupe_key"])
		})
	}
}

// TestPendingWaitKeepsTheWindow: a node run that takes a pending event looks
// at no new event, so the node's window stays at the end of its last
// node run that subscribed: a review posted while the workflow run worked before
// that node run is taken by the node's next node run.
func TestPendingWaitKeepsTheWindow(t *testing.T) {
	h := newEventsHarness(t)
	require.NoError(t, h.types.Register("work", actNode{fn: func() {
		h.clock.Advance(time.Minute)
		h.observe(humanEvent("github.pr_review_submitted", "r", h.clock.Now()))
		h.clock.Advance(time.Minute)
	}}))
	h.tick(time.Hour)
	d := def("d",
		waitFor("w", map[string]string{"github.pr_comment_added": "route", "github.pr_review_submitted": "done"}, "github.pr_comment_added", "github.pr_review_submitted"),
		script("route", "return { port: vars.n === 0 ? 'work' : 'later', vars: { n: vars.n + 1 } }", map[string]string{"work": "work", "later": "later"}),
		n("work", "work", on("done", "w"), nil),
		n("later", "tick", on("done", "w"), nil),
		end("done"))
	d.Vars = map[string]any{"n": 0}
	h.put(d)
	now := h.clock.Now()
	for _, ev := range []core.Event{humanEvent("github.pr_comment_added", "c1", now), humanEvent("github.pr_comment_added", "c2", now.Add(time.Millisecond))} {
		_, err := h.inbox.Add(h.ctx, ev)
		require.NoError(t, err)
	}
	h.start("i", "d", nil)
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"c1", "c2", "r"}, h.state("i").Consumed, "w#2 took c2 pending; r, posted during work, reaches w#3")
}

// TestTriggerEventNotTakenByWait: a workflow run started by an event that
// waits for the same type (a resume label) does not take the event that
// started it, even observed at the workflow run's first node run (same clock).
func TestTriggerEventNotTakenByWait(t *testing.T) {
	h := newEventsHarness(t)
	d := def("d",
		waitFor("resume", map[string]string{"jira.label_added": "done"}, "jira.label_added"),
		end("done"))
	d.Trigger = &core.Trigger{On: "jira.label_added"}
	h.put(d)
	d, err := h.defs.Latest(h.ctx, "d")
	require.NoError(t, err)
	starter := events.NewStarter(events.StarterDeps{Defs: h.defs, Validator: anyInput{}, Host: h.host})
	h.router = events.NewRouter(events.RouterDeps{Subscriptions: h.subs, Host: h.host, WorkflowRuns: h.inst,
		Triggers: events.NewTriggerIndex([]core.Workflow{d}), Starter: starter})
	label := core.Event{Type: "jira.label_added", Subject: "jira:ABC-1", DedupeKey: "label-1", At: h.clock.Now(),
		Actor: core.Actor{Login: "carol"}, Data: map[string]any{"label": "ai"}}
	h.observe(label)
	h.idle()
	id := events.TriggeredID("d", label)
	inst, err := h.inst.Get(h.ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status, "the wait took the trigger event")
	require.Equal(t, []string{"label-1"}, h.state(id).Consumed)

	resume := label
	resume.DedupeKey = "label-2"
	h.observe(resume)
	inst = h.wait(id)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, "label-2", h.state(id).Outputs["resume"]["dedupe_key"])
}

type anyInput struct{}

func (anyInput) ValidateInput(core.Workflow, map[string]any) error { return nil }

// TestEventWindowSurvivesCrash: the windows come from journaled node run
// starts, so a crash after any journal entry replays to the same journal
// and the same consumed events. The review is observed during the first
// of two ticks after the wait's first node run: only the window since that
// node run ended (not the start of the previous node) contains it.
func TestEventWindowSurvivesCrash(t *testing.T) {
	setup := func(t *testing.T) *eventsHarness {
		h := newEventsHarness(t)
		require.NoError(t, h.types.Register("work", actNode{fn: func() {
			h.clock.Advance(30 * time.Second)
			// a replayed node run runs again: the event is observed once
			ev := humanEvent("github.pr_review_submitted", "r", h.clock.Now())
			isNew, err := h.inbox.Add(h.ctx, ev)
			require.NoError(t, err)
			if isNew {
				require.NoError(t, h.router.Route(h.ctx, ev))
			}
			h.clock.Advance(30 * time.Second)
		}}))
		h.tick(time.Minute)
		h.put(def("d",
			waitFor("w", map[string]string{"github.pr_comment_added": "t1", "github.pr_review_submitted": "done"}, "github.pr_comment_added", "github.pr_review_submitted"),
			n("t1", "work", on("done", "t2"), nil),
			n("t2", "tick", on("done", "w"), nil),
			end("done")))
		_, err := h.inbox.Add(h.ctx, humanEvent("github.pr_comment_added", "c", h.clock.Now()))
		require.NoError(t, err)
		return h
	}
	clean := setup(t)
	clean.start("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, clean.wait("i").Status)
	require.Equal(t, []string{"c", "r"}, clean.state("i").Consumed)
	journal := clean.host.Journal("i")
	for i := range journal {
		t.Run(fmt.Sprintf("%02d %s", i, journal[i]), func(t *testing.T) {
			h := setup(t)
			h.host.CrashAfter("i", i)
			h.start("i", "d", nil)
			<-h.host.Crashed()
			require.NoError(t, h.host.Launch(context.Background()))
			inst := h.wait("i")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			require.Equal(t, []string{"c", "r"}, h.state("i").Consumed)
			require.Equal(t, journal, h.host.Journal("i"))
		})
	}
}
