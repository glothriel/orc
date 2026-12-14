package events_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

type failingSource struct{ *fakeSource }

func (failingSource) Changed(context.Context, core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	return nil, core.PollCursor{}, errors.New("rate limited")
}

func subFor(id, item string) core.Subscription {
	return core.Subscription{ID: id, WorkflowRunID: "w", Events: []core.EventFilter{{Type: "t", Match: map[string]any{"item": item}}}}
}

func TestPollerEnqueuesSubscribed(t *testing.T) {
	ctx := context.Background()
	clock := sysmem.NewClock(t0)
	src := newFakeSource(clock)
	subs := storemem.NewSubscriptions()
	q := &recordingQueue{}
	p := events.NewPoller("test", time.Minute, events.PollerDeps{Source: src, Cursors: storemem.NewCursors(), Subscriptions: subs, Queue: q, Clock: clock})

	require.NoError(t, subs.Add(ctx, subFor("w/n/1", "7")))
	require.NoError(t, subs.Add(ctx, subFor("w/n/2", "7")))
	src.set("7")
	src.set("8")
	require.NoError(t, p.Poll(ctx))
	require.Equal(t, []string{"7", "8"}, q.ids(), "deduplicated with the changed refs")

	q.refs = nil
	require.NoError(t, p.Poll(ctx))
	require.Equal(t, []string{"7"}, q.ids(), "a subscribed ref that search does not return is enqueued again")

	require.NoError(t, subs.Remove(ctx, "w/n/1"))
	require.NoError(t, subs.Remove(ctx, "w/n/2"))
	q.refs = nil
	require.NoError(t, p.Poll(ctx))
	require.Empty(t, q.ids(), "not after the subscription is removed")
}

func TestPollerEnqueuesSubscribedWhenChangedFails(t *testing.T) {
	ctx := context.Background()
	clock := sysmem.NewClock(t0)
	subs := storemem.NewSubscriptions()
	require.NoError(t, subs.Add(ctx, subFor("w/n/1", "7")))
	q := &recordingQueue{}
	p := events.NewPoller("test", time.Minute, events.PollerDeps{Source: failingSource{newFakeSource(clock)}, Cursors: storemem.NewCursors(), Subscriptions: subs, Queue: q, Clock: clock})
	require.Error(t, p.Poll(ctx))
	require.Equal(t, []string{"7"}, q.ids())
}
