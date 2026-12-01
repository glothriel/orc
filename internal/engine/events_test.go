package engine_test

import (
	"context"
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
	h := newHarness(t, func(d *engine.Deps) { d.Events = events.NewWaiter(subs, inbox) })
	return &eventsHarness{harness: h, inbox: inbox, subs: subs,
		router: events.NewRouter(events.RouterDeps{Subscriptions: subs, Host: h.host, Triggers: events.NewTriggerIndex(nil)})}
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
// inside its visit.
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
		h.observe(humanEvent("pr.merged", "merged", h.clock.Now()))
		h.clock.Advance(time.Second)
	}}))
	h.put(def("d",
		n("note", "act", on("done", "merged"), nil),
		n("merged", "wait", on("event", "done"), map[string]any{"event": "pr.merged", "match": map[string]any{"pr": "org/api#1"}}),
		end("done")))
	h.start("i", "d", nil)
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.InstanceSuccess, inst.Status, "the merge observed before the wait started is lost")
	require.Equal(t, "merged", h.state("i").Event.DedupeKey)
	require.Equal(t, []string{"merged"}, h.state("i").Consumed)
}

// TestWaitDoesNotRedeliverConsumedEvent: two waits in a row for the same
// type; the second one's Since (the first wait's start) precedes the event
// the first one consumed, which must not be delivered again.
func TestWaitDoesNotRedeliverConsumedEvent(t *testing.T) {
	h := newEventsHarness(t)
	wait := func(id, next string) core.NodeSpec {
		return n(id, "wait", on("event", next), map[string]any{"event": "pr.comment_added"})
	}
	h.put(def("d", wait("w1", "w2"), wait("w2", "done"), end("done")))
	h.start("i", "d", nil)
	h.idle()
	h.clock.Advance(time.Second)
	h.observe(humanEvent("pr.comment_added", "c1", h.clock.Now()))
	h.idle()
	inst, err := h.inst.Get(h.ctx, "i")
	require.NoError(t, err)
	require.Equal(t, core.InstanceRunning, inst.Status, "w2 took the event w1 consumed")
	h.clock.Advance(time.Second)
	h.observe(humanEvent("pr.comment_added", "c2", h.clock.Now()))
	inst = h.wait("i")
	require.Equal(t, core.InstanceSuccess, inst.Status, inst.Error)
	require.Equal(t, "c1", h.state("i").Outputs["w1"]["dedupe_key"])
	require.Equal(t, "c2", h.state("i").Outputs["w2"]["dedupe_key"])
	require.Equal(t, []string{"c1", "c2"}, h.state("i").Consumed)
}
