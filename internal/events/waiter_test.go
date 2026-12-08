package events_test

import (
	"context"
	"encoding/json"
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
	}), nil)
	f.waiter = w
	f.host = durablemem.NewHost(f.clock, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		req := core.WaitRequest{SubscriptionID: in.WorkflowRunID + "/w/1", WorkflowRunID: in.WorkflowRunID, Prefix: "w#1",
			Events: []core.EventFilter{{Type: "github.pr_comment_added"}}, Since: t0}
		if in.Input["none"] == true {
			req.Events = nil
		}
		if m, ok := in.Input["match"].(map[string]any); ok && req.Events != nil {
			req.Events[0].Match = m
		}
		if tm, ok := in.Input["timeout"].(float64); ok {
			req.Timeout = time.Duration(tm) * time.Minute
		}
		if p, ok := in.Input["pending"]; ok {
			b, _ := json.Marshal(p)
			_ = json.Unmarshal(b, &req.Pending)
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
	w := events.NewWaiter(subs, inbox, sender(func(context.Context, string, string, any) error { return nil }), nil)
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
