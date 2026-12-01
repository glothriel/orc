package events_test

import (
	"context"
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
	clock   *sysmem.Clock
	subs    *storemem.Subscriptions
	inbox   *storemem.Inbox
	host    *durablemem.Host
	results chan core.WaitResult
	router  *events.EventRouter
}

// newWaitFixture runs workflows that wait once with the request taken from
// the instance input: types, match, since (minutes after t0), timeout.
func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	f := &waitFixture{clock: sysmem.NewClock(t0), subs: storemem.NewSubscriptions(), inbox: storemem.NewInbox(), results: make(chan core.WaitResult, 10)}
	w := events.NewWaiter(f.subs, f.inbox)
	f.host = durablemem.NewHost(f.clock, func(ctx context.Context, d core.Durable, in core.RunInput) error {
		req := core.WaitRequest{SubscriptionID: in.InstanceID + "/w/1", InstanceID: in.InstanceID, Prefix: "w#1",
			Types: []string{"pr.comment_added"}, Since: t0}
		if m, ok := in.Input["match"].(map[string]any); ok {
			req.Match = m
		}
		if tm, ok := in.Input["timeout"].(float64); ok {
			req.Timeout = time.Duration(tm) * time.Minute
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
	require.NoError(t, f.host.Start(context.Background(), core.RunInput{InstanceID: id, Input: input}))
}

func comment(key string, at time.Time, bot bool) core.Event {
	return core.Event{Type: "pr.comment_added", Subject: "github:org/api#1", DedupeKey: key, At: at,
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
