package engine_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/engine"
	"orc/internal/events"
	storemem "orc/internal/store/memory"
)

// eventsHarness is the harness with the real event waiter and router on
// in-memory subscriptions and inbox.
type eventsHarness struct {
	*harness
	inbox  *storemem.Inbox
	subs   *storemem.Subscriptions
	router *events.EventRouter
}

func newEventsHarness(t *testing.T) *eventsHarness {
	t.Helper()
	inbox, subs := storemem.NewInbox(), storemem.NewSubscriptions()
	var h *harness
	send := sender(func(ctx context.Context, id, topic string, msg any) error { return h.host.Send(ctx, id, topic, msg) })
	h = newHarness(t, func(d *engine.Deps) { d.Events = events.NewWaiter(subs, inbox, send, nil, d.Clock) })
	return &eventsHarness{harness: h, inbox: inbox, subs: subs,
		router: events.NewRouter(events.RouterDeps{Subscriptions: subs, Host: h.host, Triggers: events.NewTriggerIndex(nil)})}
}

type sender func(ctx context.Context, id, topic string, msg any) error

func (f sender) Send(ctx context.Context, id, topic string, msg any) error {
	return f(ctx, id, topic, msg)
}

// observe does what reconcile does with a new event: inbox, then route.
func (h *eventsHarness) observe(ev core.Event) {
	h.t.Helper()
	isNew, err := h.inbox.Add(h.ctx, ev)
	require.NoError(h.t, err)
	require.True(h.t, isNew)
	require.NoError(h.t, h.router.Route(h.ctx, ev))
}

func humanEvent(typ, key string, at time.Time) core.Event {
	return core.Event{Type: typ, Subject: "github:org/api#1", DedupeKey: key, At: at,
		Actor: core.Actor{Login: "carol"}, Data: map[string]any{"pr": "org/api#1"}}
}

// actNode is a node whose effect a human reacts to at once: fn runs
// inside its node run.
type actNode struct{ fn func() }

func (actNode) Ports(core.NodeSpec) []string                                  { return []string{"done"} }
func (actNode) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }
func (a actNode) Execute(context.Context, core.ExecContext, core.NodeSpec) (core.Outcome, error) {
	a.fn()
	return core.Outcome{Port: "done", Output: map[string]any{}}, nil
}

// TestWaitSeesEventsSincePreviousNode: a human merges while the node
// before the wait still runs (asked to merge, the human was faster than
// the engine); the event was observed before the wait node started and
// before any subscription existed, and it is still delivered.
func TestWaitSeesEventsSincePreviousNode(t *testing.T) {
	h := newEventsHarness(t)
	require.NoError(t, h.types.Register("act", actNode{fn: func() {
		h.clock.Advance(time.Second)
		h.observe(humanEvent("github.pr_merged", "merged", h.clock.Now()))
		h.clock.Advance(time.Second)
	}}))
	h.put(def("d",
		n("note", "act", on("done", "merged"), nil),
		n("merged", "wait", on("github.pr_merged", "done"), map[string]any{"event": []any{map[string]any{"type": "github.pr_merged", "match": map[string]any{"pr": "org/api#1"}}}}),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, "the merge observed before the wait started is lost")
	require.Equal(t, "merged", h.state("i").Outputs["merged"]["dedupe_key"])
	require.Equal(t, []string{"merged"}, h.state("i").Consumed)
}

// TestWaitDoesNotRedeliverConsumedEvent: two waits in a row for the same
// type; the second one's Since (the first wait's start) precedes the event
// the first one consumed, which must not be delivered again.
func TestWaitDoesNotRedeliverConsumedEvent(t *testing.T) {
	h := newEventsHarness(t)
	wait := func(id, next string) core.NodeSpec {
		return n(id, "wait", on("github.pr_comment_added", next), map[string]any{"event": []any{map[string]any{"type": "github.pr_comment_added"}}})
	}
	h.put(def("d", wait("w1", "w2"), wait("w2", "done"), end("done")))
	h.start("i", "d", nil)
	h.idle()
	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_comment_added", "c1", h.clock.Now()))
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status, "w2 took the event w1 consumed")
	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_comment_added", "c2", h.clock.Now()))
	inst = h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, "c1", h.state("i").Outputs["w1"]["dedupe_key"])
	require.Equal(t, "c2", h.state("i").Outputs["w2"]["dedupe_key"])
	require.Equal(t, []string{"c1", "c2"}, h.state("i").Consumed)
}

// tick registers the node type "tick": it advances the clock by d during
// its node run, so a later wait's Since lies after the events delivered
// before it (they reach that wait only as pending events).
func (h *eventsHarness) tick(d time.Duration) {
	h.t.Helper()
	require.NoError(h.t, h.types.Register("tick", actNode{fn: func() { h.clock.Advance(d) }}))
}

func waitFor(id string, on map[string]string, types ...string) core.NodeSpec {
	var evs []any
	for _, t := range types {
		evs = append(evs, map[string]any{"type": t})
	}
	return n(id, "wait", on, map[string]any{"event": evs})
}

// TestWaitKeepsEventsDeliveredTogether reproduces a final pull request
// that was approved and merged in one poll batch (or while the workflow run
// was down): the wait takes the approval, a script ignores it and the
// wait runs again and takes the merge, pending since the first node run.
func TestWaitKeepsEventsDeliveredTogether(t *testing.T) {
	h := newEventsHarness(t)
	h.tick(time.Minute)
	h.put(def("d",
		waitFor("human", map[string]string{"github.pr_review_submitted": "triage", "github.pr_merged": "done"}, "github.pr_review_submitted", "github.pr_merged"),
		n("triage", "tick", on("done", "ignore"), nil),
		script("ignore", "return { port: 'ignore' }", map[string]string{"ignore": "human"}),
		end("done")))
	for _, ev := range []core.Event{humanEvent("github.pr_review_submitted", "approve", h.clock.Now()), humanEvent("github.pr_merged", "merge", h.clock.Now().Add(time.Millisecond))} {
		_, err := h.inbox.Add(h.ctx, ev)
		require.NoError(t, err)
	}
	h.start("i", "d", nil)
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	require.Equal(t, []string{"approve", "merge"}, st.Consumed)
	require.Equal(t, 2, st.NodeRuns["human"])
	require.Empty(t, st.Pending, "taken, and cleared at the end anyway")
}

// TestPendingEventWaitsForAMatchingWait: a leftover that the next wait
// does not accept stays pending and is taken by a later wait that does;
// an event never delivered to a wait of the workflow run is never pending.
func TestPendingEventWaitsForAMatchingWait(t *testing.T) {
	h := newEventsHarness(t)
	h.tick(0)
	h.put(def("d",
		waitFor("w1", map[string]string{"github.pr_comment_added": "w2"}, "github.pr_comment_added"),
		waitFor("w2", map[string]string{"github.pr_merged": "later"}, "github.pr_merged"),
		n("later", "tick", on("done", "w3"), nil),
		waitFor("w3", map[string]string{"github.pr_comment_added": "done", "github.pr_label_added": "done"}, "github.pr_comment_added", "github.pr_label_added"),
		end("done")))
	now := h.clock.Now()
	for _, ev := range []core.Event{
		humanEvent("github.pr_comment_added", "c1", now),
		humanEvent("github.pr_comment_added", "c2", now.Add(time.Millisecond)),
		humanEvent("github.pr_label_added", "label", now.Add(2*time.Millisecond)), // w1 does not accept it
	} {
		_, err := h.inbox.Add(h.ctx, ev)
		require.NoError(t, err)
	}
	h.start("i", "d", nil)
	h.idle()
	st := h.state("i") // saved when w1 ended; w2 waits
	require.Equal(t, "w1", st.Node)
	require.Equal(t, []string{"c1"}, st.Consumed)
	require.Len(t, st.Pending, 1)
	require.Equal(t, "c2", st.Pending[0].DedupeKey, "w2 does not accept it; it stays pending")

	h.clock.Advance(time.Hour) // w3's Since (the start of "later") is an hour after c2
	h.observe(humanEvent("github.pr_merged", "m", h.clock.Now()))
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st = h.state("i")
	require.Equal(t, []string{"c1", "m", "c2"}, st.Consumed, "w3 takes the pending comment, an hour old, not the label w1 never received")
	require.Empty(t, st.Pending)
}

// TestPendingSurvivesCrash: a crash after any journal entry of the
// approve-and-merge run replays to the same end: the leftover is journaled
// with the unsubscribe step, the pending state derives from it.
func TestPendingSurvivesCrash(t *testing.T) {
	setup := func(t *testing.T) *eventsHarness {
		h := newEventsHarness(t)
		h.tick(time.Minute)
		h.put(def("d",
			waitFor("human", map[string]string{"github.pr_review_submitted": "triage", "github.pr_merged": "done"}, "github.pr_review_submitted", "github.pr_merged"),
			n("triage", "tick", on("done", "ignore"), nil),
			script("ignore", "return { port: 'ignore' }", map[string]string{"ignore": "human"}),
			end("done")))
		for _, ev := range []core.Event{humanEvent("github.pr_review_submitted", "approve", h.clock.Now()), humanEvent("github.pr_merged", "merge", h.clock.Now().Add(time.Millisecond))} {
			_, err := h.inbox.Add(h.ctx, ev)
			require.NoError(t, err)
		}
		return h
	}
	clean := setup(t)
	clean.start("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, clean.wait("i").Status)
	journal := clean.host.Journal("i")
	require.Contains(t, journal, "human#1/unsubscribe")
	for i := range journal {
		t.Run(fmt.Sprintf("%02d %s", i, journal[i]), func(t *testing.T) {
			h := setup(t)
			h.host.CrashAfter("i", i)
			h.start("i", "d", nil)
			<-h.host.Crashed()
			require.NoError(t, h.host.Launch(h.ctx))
			inst := h.wait("i")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			require.Equal(t, []string{"approve", "merge"}, h.state("i").Consumed)
			require.Equal(t, journal, h.host.Journal("i"))
		})
	}
}

// TestPRWaitPattern: the shape of examples/pr-wait.yaml. A conflict loops
// back to the wait, an approving review leaves it where it is, a merge ends.
func TestPRWaitPattern(t *testing.T) {
	h := newEventsHarness(t)
	h.tick(time.Millisecond)
	h.put(def("d",
		waitFor("wait", map[string]string{"github.pr_merged": "done", "github.pr_conflicted": "fix"}, "github.pr_merged", "github.pr_conflicted"),
		n("fix", "tick", on("done", "wait"), nil),
		end("done")))
	h.start("i", "d", nil)
	h.idle()

	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_review_submitted", "approve", h.clock.Now()))
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status)
	require.Empty(t, h.state("i").Consumed, "an approving review is not accepted by the wait")

	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_conflicted", "c1", h.clock.Now()))
	h.idle()
	require.Equal(t, 1, h.state("i").NodeRuns["wait"], "one finished number: the conflict")
	require.Equal(t, []string{"c1"}, h.state("i").Consumed)
	require.Equal(t, 1, h.state("i").NodeRuns["fix"])

	h.clock.Advance(time.Second)
	h.observe(humanEvent("github.pr_merged", "m1", h.clock.Now()))
	inst = h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
}

// TestWaitBatchOutputsEvents: a wait with batch takes the burst of one
// entry together; nodes.<id> is the newest, events the whole batch, all
// consumed.
func TestWaitBatchOutputsEvents(t *testing.T) {
	h := newEventsHarness(t)
	h.put(def("d",
		n("w", "wait", on("github.pr_comment_added", "done"), map[string]any{
			"event": []any{map[string]any{"type": "github.pr_comment_added"}},
			"batch": map[string]any{"max": 5.0, "quiet": "2m", "max_delay": "10m"},
		}),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	for _, k := range []string{"c1", "c2", "c3"} {
		h.clock.Advance(time.Minute)
		h.observe(humanEvent("github.pr_comment_added", k, h.clock.Now()))
		h.idle()
	}
	h.clock.Advance(2 * time.Minute)
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st := h.state("i")
	require.Equal(t, "c3", st.Outputs["w"]["dedupe_key"])
	evs, ok := st.Outputs["w"]["events"].([]any)
	require.True(t, ok)
	require.Len(t, evs, 3)
	require.Equal(t, "c1", evs[0].(map[string]any)["dedupe_key"])
	require.Equal(t, []string{"c1", "c2", "c3"}, st.Consumed)
}

// TestWaitPriorityTakesHighestFirst: both events are in the inbox when the
// wait starts; the later pr_merged has the higher priority and is taken
// before the older comment; without priority the comment would win.
func TestWaitPriorityTakesHighestFirst(t *testing.T) {
	h := newEventsHarness(t)
	h.tick(time.Minute)
	h.put(def("d",
		n("w", "wait", on("github.pr_merged", "done", "github.pr_comment_added", "done"), map[string]any{
			"event": []any{
				map[string]any{"type": "github.pr_comment_added"},
				map[string]any{"type": "github.pr_merged", "priority": 10.0},
			},
		}),
		end("done")))
	now := h.clock.Now()
	for _, ev := range []core.Event{humanEvent("github.pr_comment_added", "c", now), humanEvent("github.pr_merged", "m", now.Add(time.Second))} {
		_, err := h.inbox.Add(h.ctx, ev)
		require.NoError(t, err)
	}
	h.start("i", "d", nil)
	inst := h.wait("i")
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, []string{"m"}, h.state("i").Consumed)
}

// probeNode records the RunStartedAt of every node run it executes.
type probeNode struct{ seen *[]time.Time }

func (probeNode) Ports(core.NodeSpec) []string                                  { return []string{"done"} }
func (probeNode) Validate(core.NodeSpec, core.ValidationContext) []core.Problem { return nil }
func (p probeNode) Execute(_ context.Context, x core.ExecContext, _ core.NodeSpec) (core.Outcome, error) {
	*p.seen = append(*p.seen, x.RunStartedAt)
	return core.Outcome{Port: "done", Output: map[string]any{}}, nil
}

// TestRunStartedAtIsCreatedAtAfterReplay: the nodes get the creation time of
// the workflow run, the journaled value of the init step, also when the
// workflow run is replayed after a crash and the clock has moved on.
func TestRunStartedAtIsCreatedAtAfterReplay(t *testing.T) {
	setup := func(t *testing.T, seen *[]time.Time) *eventsHarness {
		h := newEventsHarness(t)
		require.NoError(t, h.types.Register("probe", probeNode{seen: seen}))
		h.put(def("d", n("p1", "probe", on("done", "p2"), nil), n("p2", "probe", on("done", "done"), nil), end("done")))
		return h
	}
	var cleanSeen []time.Time
	clean := setup(t, &cleanSeen)
	clean.start("i", "d", nil)
	require.Equal(t, core.WorkflowRunSuccess, clean.wait("i").Status)
	journal := clean.host.Journal("i")
	require.Equal(t, "init", journal[0])
	require.Len(t, cleanSeen, 2)
	for i := range journal {
		t.Run(fmt.Sprintf("%02d %s", i, journal[i]), func(t *testing.T) {
			var seen []time.Time
			h := setup(t, &seen)
			h.host.CrashAfter("i", i)
			h.start("i", "d", nil)
			<-h.host.Crashed()
			h.clock.Advance(time.Hour)
			require.NoError(t, h.host.Launch(h.ctx))
			inst := h.wait("i")
			require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
			require.NotEmpty(t, seen)
			for _, got := range seen {
				require.True(t, inst.CreatedAt.Equal(got), "RunStartedAt %v, CreatedAt %v", got, inst.CreatedAt)
			}
		})
	}
}
