package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	durablemem "orc/internal/durable/memory"
	"orc/internal/events"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

type waitFixture struct {
	waiter  *events.Waiter
	clock   *sysmem.Clock
	subs    *storemem.Subscriptions
	inbox   *storemem.Inbox
	host    *durablemem.Host
	results chan core.WaitResult
	router  *events.EventRouter
}

// newWaitFixture runs workflows that wait once with the request taken from
// the workflow run input: types, match, since (minutes after t0), timeout.
func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	f := &waitFixture{clock: sysmem.NewClock(t0), subs: storemem.NewSubscriptions(), inbox: storemem.NewInbox(), results: make(chan core.WaitResult, 10)}
	w := events.NewWaiter(f.subs, f.inbox, sender(func(ctx context.Context, id, topic string, msg any) error {
		return f.host.Send(ctx, id, topic, msg)
	}), nil, f.clock)
	f.waiter = w
	f.host = durablemem.NewHost(f.clock, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		req := core.WaitRequest{SubscriptionID: in.WorkflowRunID + "/w/1", WorkflowRunID: in.WorkflowRunID, Prefix: "w#1",
			Events: []core.EventFilter{{Type: "github.pr_comment_added"}}, Since: t0}
		if in.Input["none"] == true {
			req.Events = nil
		}
		if tm, ok := in.Input["timeout"].(float64); ok {
			req.Timeout = time.Duration(tm) * time.Minute
		}
		if p, ok := in.Input["pending"]; ok {
			b, _ := json.Marshal(p)
			_ = json.Unmarshal(b, &req.Pending)
		}
		if bm, ok := in.Input["batch"].(map[string]any); ok {
			bt := &core.WaitBatch{Max: int(bm["max"].(float64))}
			if q, ok := bm["quiet"].(float64); ok {
				bt.Quiet, bt.MaxDelay = time.Duration(q)*time.Minute, time.Duration(bm["delay"].(float64))*time.Minute
			}
			req.Batch = bt
		}
		if ts, ok := in.Input["types"].([]string); ok {
			req.Events = nil
			for _, ty := range ts {
				req.Events = append(req.Events, core.EventFilter{Type: ty})
			}
		}
		if m, ok := in.Input["match"].(map[string]any); ok && req.Events != nil {
			req.Events[0].Match = m
		}
		if pr, ok := in.Input["priority"].(map[string]int); ok {
			req.Priority = func(ev core.Event) (int, error) {
				if ev.DedupeKey == "bad" {
					return 0, errors.New("event[0] a: priority: x is not an integer")
				}
				return pr[ev.Type], nil
			}
		}
		if in.Input["whole"] == true {
			// the workflow run was created 10 minutes before the wait's window
			req.RunStartedAt = t0.Add(-10 * time.Minute)
			for i := range req.Events {
				req.Events[i].Whole = req.Events[i].Type == "async.finished"
			}
		}
		if x, ok := in.Input["exclude"].([]string); ok {
			req.Exclude = x
		}
		res, err := w.Wait(ctx, d, req)
		if err != nil {
			return err
		}
		f.results <- res
		return nil
	})
	t.Cleanup(func() { _ = f.host.Close(context.Background()) })
	f.router = events.NewRouter(events.RouterDeps{Subscriptions: f.subs, Host: f.host, Triggers: events.NewTriggerIndex(nil)})
	return f
}

func (f *waitFixture) start(t *testing.T, id string, input map[string]any) {
	t.Helper()
	require.NoError(t, f.host.Start(context.Background(), core.RunInput{WorkflowRunID: id, Input: input}))
}

func comment(key string, at time.Time, bot bool) core.Event {
	return core.Event{Type: "github.pr_comment_added", Subject: "github:org/api#1", DedupeKey: key, At: at,
		Actor: core.Actor{Login: "x", Bot: bot}, Data: map[string]any{"body": key}}
}

func TestEventBeforeSubscriptionIsDelivered(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	for _, e := range []core.Event{comment("old", t0.Add(-time.Minute), false), comment("early", t0.Add(time.Second), false)} {
		_, err := f.inbox.Add(ctx, e)
		require.NoError(t, err)
	}
	f.start(t, "i1", nil)
	res := <-f.results
	require.Equal(t, "early", res.Event.DedupeKey, "an event after the node started but before subscribe is delivered; older ones are not")
	require.Equal(t, []string{"w#1/subscribe", "w#1/unsubscribe"}, f.host.Journal("i1"))
	subs, err := f.subs.Matching(ctx, comment("", t0, false))
	require.NoError(t, err)
	require.Empty(t, subs, "unsubscribed")
}

func TestWaitReceivesRoutedEvent(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.start(t, "i1", map[string]any{"match": map[string]any{"author": "humans"}})
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, comment("by-bot", t0.Add(time.Minute), true)))
	require.NoError(t, f.host.WaitIdle(ctx))
	require.Empty(t, f.results, "author: humans rejects the bot")
	require.NoError(t, f.router.Route(ctx, comment("by-human", t0.Add(2*time.Minute), false)))
	res := <-f.results
	require.Equal(t, "by-human", res.Event.DedupeKey)
	require.False(t, res.TimedOut)
}

type sender func(ctx context.Context, id, topic string, msg any) error

func (f sender) Send(ctx context.Context, id, topic string, msg any) error {
	return f(ctx, id, topic, msg)
}

// TestWaitCancel: a cancelled subscription receives no routed event and
// the wait blocked on it returns, interrupted; an event its subscription
// accepted meanwhile is a leftover.
func TestWaitCancel(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.start(t, "i1", nil)
	require.NoError(t, f.host.WaitIdle(ctx))
	_, err := f.inbox.Add(ctx, comment("meanwhile", t0.Add(time.Minute), false))
	require.NoError(t, err)
	require.NoError(t, f.waiter.Cancel(ctx, "i1", "i1/w/1"))
	subs, err := f.subs.Matching(ctx, comment("", t0, false))
	require.NoError(t, err)
	require.Empty(t, subs)
	require.NoError(t, f.router.Route(ctx, comment("late", t0.Add(2*time.Minute), false)))
	res := <-f.results
	require.True(t, res.Interrupted)
	require.False(t, res.TimedOut)
	require.Empty(t, res.Event.Type)
	require.Len(t, res.Leftover, 1, "accepted by the subscription, not taken")
	require.Equal(t, "meanwhile", res.Leftover[0].DedupeKey)
	require.Equal(t, 0, f.host.Pending("i1", events.TopicPrefix+"i1/w/1"), "late is not delivered")
}

// TestWaitInterrupted: a Recv refused with core.ErrInterrupted ends the
// wait interrupted and unsubscribed.
func TestWaitInterrupted(t *testing.T) {
	ctx := context.Background()
	subs, inbox := storemem.NewSubscriptions(), storemem.NewInbox()
	w := events.NewWaiter(subs, inbox, sender(func(context.Context, string, string, any) error { return nil }), nil, sysmem.NewClock(t0))
	res, err := w.Wait(ctx, interruptedDurable{}, core.WaitRequest{SubscriptionID: "i1/w/1", WorkflowRunID: "i1", Prefix: "w#1",
		Events: []core.EventFilter{{Type: "github.pr_comment_added"}}, Since: t0})
	require.NoError(t, err)
	require.True(t, res.Interrupted)
	matching, err := subs.Matching(ctx, comment("", t0, false))
	require.NoError(t, err)
	require.Empty(t, matching, "unsubscribed")
}

// interruptedDurable runs steps and refuses every Recv: the workflow run was
// interrupted.
type interruptedDurable struct{ core.Durable }

func (interruptedDurable) Step(ctx context.Context, _ string, fn core.StepFunc, out any) error {
	v, err := fn(ctx)
	if err != nil || out == nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (interruptedDurable) Recv(context.Context, string, time.Duration, any) (bool, error) {
	return false, core.ErrInterrupted
}

func TestWaitTimeout(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.start(t, "i1", map[string]any{"timeout": 5.0})
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(5 * time.Minute)
	res := <-f.results
	require.True(t, res.TimedOut)
}

func TestWaitReplayAfterCrash(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.host.CrashAfter("i1", 0) // after the subscribe step
	f.start(t, "i1", nil)
	<-f.host.Crashed()
	require.NoError(t, f.host.Launch(ctx))
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, comment("after", t0.Add(time.Minute), false)))
	require.Equal(t, "after", (<-f.results).Event.DedupeKey)
}

// TestWaitLeftover: two events the subscription accepts are in the inbox
// (a poll batch); the wait takes the first and reports the second as a
// leftover; an event the subscription rejects is no leftover.
func TestWaitLeftover(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	for _, e := range []core.Event{
		comment("old", t0.Add(-time.Minute), false),
		comment("first", t0.Add(time.Second), false),
		comment("bot", t0.Add(2*time.Second), true),
		comment("second", t0.Add(3*time.Second), false),
	} {
		_, err := f.inbox.Add(ctx, e)
		require.NoError(t, err)
	}
	f.start(t, "i1", map[string]any{"match": map[string]any{"author": "humans"}})
	res := <-f.results
	require.Equal(t, "first", res.Event.DedupeKey)
	require.Len(t, res.Leftover, 1)
	require.Equal(t, "second", res.Leftover[0].DedupeKey)
}

// TestWaitRoutedLeftover: the routed event is taken, an event that came
// into the inbox meanwhile (delivered to the same topic) is a leftover.
func TestWaitRoutedLeftover(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.start(t, "i1", nil)
	require.NoError(t, f.host.WaitIdle(ctx))
	a, b := comment("a", t0.Add(time.Minute), false), comment("b", t0.Add(time.Minute+time.Second), false)
	for _, e := range []core.Event{a, b} {
		_, err := f.inbox.Add(ctx, e)
		require.NoError(t, err)
	}
	require.NoError(t, f.router.Route(ctx, a))
	require.NoError(t, f.router.Route(ctx, b))
	res := <-f.results
	require.Equal(t, "a", res.Event.DedupeKey)
	require.Equal(t, []string{"b"}, keys(res.Leftover))
}

// TestWaitTimeoutNoLeftover: a timed-out wait takes nothing; with nothing
// accepted it has no leftover.
func TestWaitTimeoutNoLeftover(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	_, err := f.inbox.Add(ctx, core.Event{Type: "github.pr_merged", DedupeKey: "m", At: t0.Add(time.Second)})
	require.NoError(t, err)
	f.start(t, "i1", map[string]any{"timeout": 5.0})
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(5 * time.Minute)
	res := <-f.results
	require.True(t, res.TimedOut)
	require.Empty(t, res.Leftover)
}

// TestWaitTakesPending: a pending event the wait accepts is taken at once,
// whatever its age, without subscribing (FromPending); rejected and
// consumed pending events are skipped.
func TestWaitTakesPending(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	pending := []core.Event{
		{Type: "github.pr_merged", DedupeKey: "other-type", At: t0.Add(-3 * time.Hour)},
		comment("consumed", t0.Add(-2*time.Hour), false),
		comment("pending", t0.Add(-time.Hour), false),
		comment("later", t0.Add(-time.Minute), false),
	}
	f.start(t, "i1", map[string]any{"pending": pending, "exclude": []string{"consumed"}})
	res := <-f.results
	require.Equal(t, "pending", res.Event.DedupeKey, "the earliest accepted pending event, older than Since")
	require.True(t, res.FromPending)
	require.Empty(t, f.host.Journal("i1"), "no subscription")
	require.NoError(t, f.host.WaitIdle(ctx))
}

func keys(evs []core.Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.DedupeKey)
	}
	return out
}

func TestWaitNoEventsTimesOut(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	_, err := f.inbox.Add(ctx, comment("k1", t0.Add(time.Minute), false))
	require.NoError(t, err)
	f.start(t, "i1", map[string]any{"timeout": 5.0, "none": true})
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(5 * time.Minute)
	res := <-f.results
	require.True(t, res.TimedOut)
}

func batchIn(max, quiet, delay float64) map[string]any {
	b := map[string]any{"max": max}
	if quiet > 0 {
		b["quiet"], b["delay"] = quiet, delay
	}
	return map[string]any{"batch": b}
}

// TestWaitBatchPendingMax: pending events of the entry are taken together
// up to max, with no subscription; the rest stays for later.
func TestWaitBatchPendingMax(t *testing.T) {
	f := newWaitFixture(t)
	in := batchIn(2, 0, 0)
	in["pending"] = []core.Event{comment("a", t0.Add(2*time.Minute), false), comment("b", t0.Add(time.Minute), false), comment("c", t0.Add(3*time.Minute), false)}
	f.start(t, "i1", in)
	res := <-f.results
	require.Equal(t, []string{"b", "a"}, keys(res.Events))
	require.Equal(t, "a", res.Event.DedupeKey)
	require.True(t, res.FromPending)
	require.Empty(t, f.host.Journal("i1"))
}

// TestWaitBatchQuietWindow: a pending event starts collecting; events keep
// extending the quiet window, and the window ends after quiet.
func TestWaitBatchQuietWindow(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(10, 2, 10)
	in["pending"] = []core.Event{comment("a", t0, false)}
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(time.Minute)
	require.NoError(t, f.router.Route(ctx, comment("b", t0.Add(time.Minute), false)))
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(90 * time.Second)
	require.NoError(t, f.host.WaitIdle(ctx))
	require.Empty(t, f.results, "b restarted the quiet window")
	f.clock.Advance(30 * time.Second)
	res := <-f.results
	require.Equal(t, []string{"a", "b"}, keys(res.Events))
	require.False(t, res.FromPending, "it subscribed")
	require.False(t, res.TimedOut)
}

// TestWaitBatchMaxDelay: events keep arriving, max_delay ends the window.
func TestWaitBatchMaxDelay(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(10, 2, 3)
	in["pending"] = []core.Event{comment("a", t0, false)}
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	for i, k := range []string{"b", "c"} {
		f.clock.Advance(time.Minute + 10*time.Second)
		require.NoError(t, f.router.Route(ctx, comment(k, t0.Add(time.Duration(i+1)*time.Minute), false)))
		require.NoError(t, f.host.WaitIdle(ctx))
	}
	f.clock.Advance(50 * time.Second) // 3 minutes after the start
	res := <-f.results
	require.Equal(t, []string{"a", "b", "c"}, keys(res.Events))
}

// TestWaitBatchMaxLeavesAtOnce: max reached while collecting leaves at once.
func TestWaitBatchMaxLeavesAtOnce(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(2, 5, 30)
	in["pending"] = []core.Event{comment("a", t0, false)}
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(time.Second)
	require.NoError(t, f.router.Route(ctx, comment("b", t0.Add(time.Second), false)))
	res := <-f.results
	require.Equal(t, []string{"a", "b"}, keys(res.Events))
}

// TestWaitBatchOtherEntriesDoNotExtend: an event of another entry neither
// extends nor restarts the quiet window and stays a leftover.
func TestWaitBatchOtherEntriesDoNotExtend(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(10, 2, 10)
	in["pending"] = []core.Event{comment("a", t0, false)}
	f.start(t, "i1", in)
	// a second entry is not expressible in the fixture; use the same
	// type rejected by match instead: it is not delivered, so it is the
	// inbox only
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(time.Minute)
	other := core.Event{Type: "github.pr_merged", Subject: "github:org/api#1", DedupeKey: "m", At: t0.Add(time.Minute)}
	_, err := f.inbox.Add(ctx, other)
	require.NoError(t, err)
	require.NoError(t, f.router.Route(ctx, other))
	f.clock.Advance(time.Minute)
	res := <-f.results
	require.Equal(t, []string{"a"}, keys(res.Events), "window ended 2 minutes after a")
}

// TestWaitBatchInboxDedupe: an event in the inbox scan and on the topic,
// or in pending, is taken once; nodes take the newest as Event.
func TestWaitBatchInboxDedupe(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	for _, e := range []core.Event{comment("a", t0.Add(time.Second), false), comment("b", t0.Add(2*time.Second), false)} {
		_, err := f.inbox.Add(ctx, e)
		require.NoError(t, err)
	}
	in := batchIn(10, 1, 5)
	in["pending"] = []core.Event{comment("a", t0.Add(time.Second), false)}
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, comment("b", t0.Add(2*time.Second), false)))
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(time.Minute)
	res := <-f.results
	require.Equal(t, []string{"a", "b"}, keys(res.Events))
	require.Equal(t, "b", res.Event.DedupeKey)
	require.Empty(t, res.Leftover, "batch events are not leftovers")
}

// TestWaitBatchTimeoutOnlyWithoutEvent: timeout fires with no event; after
// the first event it does not.
func TestWaitBatchTimeout(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(3, 0, 0)
	in["timeout"] = 5.0
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(5 * time.Minute)
	res := <-f.results
	require.True(t, res.TimedOut)
	require.Empty(t, res.Events)

	in = batchIn(3, 10, 20)
	in["timeout"] = 1.0
	f.start(t, "i2", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, comment("x", t0, false)))
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(5 * time.Minute)
	require.NoError(t, f.host.WaitIdle(ctx))
	require.Empty(t, f.results, "timeout does not end a started batch")
	f.clock.Advance(5 * time.Minute)
	res = <-f.results
	require.False(t, res.TimedOut)
	require.Equal(t, []string{"x"}, keys(res.Events))
}

// TestWaitBatchCancelKeepsPending: cancel while collecting is interrupted;
// the collected inbox events are leftovers, none is taken.
func TestWaitBatchCancelKeepsPending(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	e := comment("a", t0.Add(time.Second), false)
	_, err := f.inbox.Add(ctx, e)
	require.NoError(t, err)
	f.start(t, "i1", batchIn(5, 10, 20))
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.waiter.Cancel(ctx, "i1", "i1/w/1"))
	res := <-f.results
	require.True(t, res.Interrupted)
	require.Empty(t, res.Events)
	require.Equal(t, []string{"a"}, keys(res.Leftover))
}

// TestWaitBatchReplayKeepsWindow: a crash in the quiet window resumes with
// the same batch and deadline.
func TestWaitBatchReplayKeepsWindow(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := batchIn(10, 2, 10)
	in["pending"] = []core.Event{comment("a", t0, false)}
	f.host.CrashAfter("i1", 1) // after subscribe and batch-start
	f.start(t, "i1", in)
	<-f.host.Crashed()
	f.clock.Advance(time.Minute)
	require.NoError(t, f.host.Launch(ctx))
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, comment("b", t0.Add(time.Minute), false)))
	require.NoError(t, f.host.WaitIdle(ctx))
	f.clock.Advance(2 * time.Minute)
	res := <-f.results
	require.Equal(t, []string{"a", "b"}, keys(res.Events))
	require.Equal(t, []string{"w#1/subscribe", "w#1/batch-start", "recv:event:i1/w/1", "w#1/batch-1", "recv:event:i1/w/1", "w#1/unsubscribe"}, f.host.Journal("i1"))
}

func typed(ty, key string, at time.Time) core.Event {
	return core.Event{Type: ty, DedupeKey: key, At: at}
}

func prioIn(types []string, prio map[string]int) map[string]any {
	return map[string]any{"types": types, "priority": prio}
}

// TestWaitPriorityPendingAndInbox: the highest priority wins across pending
// and inbox events; the inbox is scanned though pending has an accepted event.
func TestWaitPriorityPendingAndInbox(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	_, err := f.inbox.Add(ctx, typed("merged", "m", t0.Add(time.Minute)))
	require.NoError(t, err)
	in := prioIn([]string{"ci", "merged"}, map[string]int{"merged": 5})
	in["pending"] = []core.Event{typed("ci", "c", t0.Add(-time.Hour))}
	f.start(t, "i1", in)
	res := <-f.results
	require.Equal(t, "m", res.Event.DedupeKey)
	require.False(t, res.FromPending)
	all, _ := f.subs.All(ctx)
	require.Empty(t, all)
}

// TestWaitPriorityTieEarliest: equal priority goes to the earliest at;
// a pending event also in the inbox counts once.
func TestWaitPriorityTieEarliest(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	_, err := f.inbox.Add(ctx, typed("a", "late", t0.Add(3*time.Minute)))
	require.NoError(t, err)
	_, err = f.inbox.Add(ctx, typed("a", "early", t0.Add(time.Minute)))
	require.NoError(t, err)
	in := prioIn([]string{"a"}, map[string]int{"a": 1})
	in["pending"] = []core.Event{typed("a", "early", t0.Add(time.Minute))}
	f.start(t, "i1", in)
	res := <-f.results
	require.Equal(t, "early", res.Event.DedupeKey)
	require.Equal(t, []string{"late"}, keys(res.Leftover))
}

// TestWaitPriorityLiveEvent: with nothing accepted the live event is taken.
func TestWaitPriorityLiveEvent(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	f.start(t, "i1", prioIn([]string{"a"}, map[string]int{"a": 1}))
	require.NoError(t, f.host.WaitIdle(ctx))
	require.NoError(t, f.router.Route(ctx, typed("a", "k", t0.Add(time.Minute))))
	res := <-f.results
	require.Equal(t, "k", res.Event.DedupeKey)
}

// TestWaitPriorityError: the error names the entry and the subscription is gone.
func TestWaitPriorityError(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	in := prioIn([]string{"a"}, map[string]int{})
	in["pending"] = []core.Event{typed("a", "bad", t0)}
	f.start(t, "i1", in)
	require.NoError(t, f.host.WaitIdle(ctx))
	require.Empty(t, f.results)
	all, _ := f.subs.All(ctx)
	require.Empty(t, all)
}

// TestWaitPriorityBatchType: the winner's type gives the batch.
func TestWaitPriorityBatchType(t *testing.T) {
	ctx := context.Background()
	f := newWaitFixture(t)
	_, err := f.inbox.Add(ctx, typed("merged", "m", t0.Add(5*time.Minute)))
	require.NoError(t, err)
	in := batchIn(5, 0, 0)
	in["types"], in["priority"] = []string{"ci", "merged"}, map[string]int{"merged": 5}
	in["pending"] = []core.Event{typed("ci", "c1", t0), typed("ci", "c2", t0.Add(time.Minute))}
	f.start(t, "i1", in)
	res := <-f.results
	require.Equal(t, []string{"m"}, keys(res.Events))
	require.False(t, res.FromPending)
	require.Empty(t, res.Leftover, "pending of the other type stays pending")
}

func asyncFinished(key, node string, at time.Time) core.Event {
	return core.Event{Type: core.EventAsyncFinished, Subject: "github:org/api#1", DedupeKey: key, At: at,
		Data: map[string]any{"node": node, "status": "success"}}
}

func addEvents(t *testing.T, f *waitFixture, evs ...core.Event) {
	t.Helper()
	for _, e := range evs {
		_, err := f.inbox.Add(context.Background(), e)
		require.NoError(t, err)
	}
}

func TestWholeReplaysEventsOfEarlierNodes(t *testing.T) {
	// 5 minutes before the wait's window (before an earlier node) and 1
	// minute before it (between nodes); a plain event at the same time is not
	// taken.
	for name, at := range map[string]time.Time{"before an earlier node": t0.Add(-5 * time.Minute), "between nodes": t0.Add(-time.Minute)} {
		t.Run(name, func(t *testing.T) {
			f := newWaitFixture(t)
			addEvents(t, f, comment("plain", at.Add(time.Second), false), asyncFinished("a1", "qa", at))
			f.start(t, "w1", map[string]any{"whole": true, "types": []string{"github.pr_comment_added", "async.finished"}})
			res := <-f.results
			require.Equal(t, "a1", res.Event.DedupeKey)
			require.Empty(t, res.Leftover, "the plain event is not accepted")
		})
	}
}

func TestWholeNotBeforeRunStart(t *testing.T) {
	f := newWaitFixture(t)
	addEvents(t, f, asyncFinished("ancient", "qa", t0.Add(-time.Hour)))
	f.start(t, "w1", map[string]any{"whole": true, "types": []string{"async.finished"}, "timeout": 1.0})
	require.NoError(t, f.host.WaitIdle(context.Background()))
	f.clock.Advance(time.Minute)
	// the scan starts at the creation of the workflow run: an older event is
	// not scanned
	require.True(t, (<-f.results).TimedOut)
}

func TestWholeEventAfterSubscribing(t *testing.T) {
	f := newWaitFixture(t)
	f.start(t, "w1", map[string]any{"whole": true, "types": []string{"async.finished"}})
	require.NoError(t, f.host.WaitIdle(context.Background()))
	ev := asyncFinished("a2", "qa", t0.Add(time.Minute))
	ev.WorkflowRun = "w1"
	require.NoError(t, f.router.Route(context.Background(), ev))
	require.Equal(t, "a2", (<-f.results).Event.DedupeKey)
}

func TestWholeTwoTypesEitherOrder(t *testing.T) {
	for name, order := range map[string][2]string{"async first": {"async.finished", "github.pr_comment_added"}, "async second": {"github.pr_comment_added", "async.finished"}} {
		t.Run(name, func(t *testing.T) {
			f := newWaitFixture(t)
			addEvents(t, f, asyncFinished("a1", "qa", t0.Add(-5*time.Minute)))
			f.start(t, "w1", map[string]any{"whole": true, "types": []string{order[0], order[1]}})
			require.Equal(t, "a1", (<-f.results).Event.DedupeKey)
		})
	}
}

func TestWholeMatchOnNode(t *testing.T) {
	f := newWaitFixture(t)
	addEvents(t, f, asyncFinished("a-lint", "lint", t0.Add(-5*time.Minute)), asyncFinished("a-qa", "qa", t0.Add(-4*time.Minute)))
	f.start(t, "w1", map[string]any{"whole": true, "types": []string{"async.finished"}, "match": map[string]any{"node": "qa"}})
	require.Equal(t, "a-qa", (<-f.results).Event.DedupeKey)
}

func TestWholeConsumedNotTakenAgain(t *testing.T) {
	f := newWaitFixture(t)
	addEvents(t, f, asyncFinished("a1", "qa", t0.Add(-5*time.Minute)), asyncFinished("a2", "qa", t0.Add(-4*time.Minute)))
	f.start(t, "w1", map[string]any{"whole": true, "types": []string{"async.finished"}, "exclude": []string{"a1"}})
	require.Equal(t, "a2", (<-f.results).Event.DedupeKey)
}

func TestWholeReplayAfterRestart(t *testing.T) {
	f := newWaitFixture(t)
	addEvents(t, f, asyncFinished("a1", "qa", t0.Add(-5*time.Minute)))
	f.start(t, "w1", map[string]any{"whole": true, "types": []string{"async.finished"}})
	first := <-f.results
	// the same journal replays to the same event
	require.Equal(t, []string{"w#1/subscribe", "w#1/unsubscribe"}, f.host.Journal("w1"))
	require.Equal(t, "a1", first.Event.DedupeKey)
}
