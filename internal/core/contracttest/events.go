package contracttest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// RunSnapshotStore runs the SnapshotStore battery.
func RunSnapshotStore(t *testing.T, newStore func(t *testing.T) core.SnapshotStore) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ref := core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#1"}
	t.Run("unknown is nil", func(t *testing.T) {
		snap, err := newStore(t).Get(ctx, ref)
		require.NoError(t, err)
		require.Nil(t, snap)
	})
	t.Run("put replaces", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Put(ctx, core.EntitySnapshot{Ref: ref, Data: map[string]any{"labels": []any{"a"}}, TakenAt: at}))
		require.NoError(t, s.Put(ctx, core.EntitySnapshot{Ref: ref, Data: map[string]any{"labels": []any{"a", "b"}}, TakenAt: at.Add(time.Minute)}))
		other := core.EntityRef{Source: "jira", Kind: "issue", ID: "org/api#1"}
		require.NoError(t, s.Put(ctx, core.EntitySnapshot{Ref: other, Data: map[string]any{"x": 1.0}, TakenAt: at}))
		snap, err := s.Get(ctx, ref)
		require.NoError(t, err)
		require.NotNil(t, snap)
		require.Equal(t, ref, snap.Ref)
		require.Equal(t, []any{"a", "b"}, snap.Data["labels"])
		require.True(t, snap.TakenAt.Equal(at.Add(time.Minute)))
	})
}

// RunInbox runs the Inbox battery.
func RunInbox(t *testing.T, newStore func(t *testing.T) core.Inbox) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ev := func(key string, min int) core.Event {
		return core.Event{Type: "github.pr_comment_added", Subject: "github:org/api#1", DedupeKey: key,
			Actor: core.Actor{Login: "alice"}, Data: map[string]any{"body": key}, At: at.Add(time.Duration(min) * time.Minute)}
	}
	t.Run("add dedupes", func(t *testing.T) {
		s := newStore(t)
		added, err := s.Add(ctx, ev("k1", 0))
		require.NoError(t, err)
		require.True(t, added)
		added, err = s.Add(ctx, ev("k1", 5))
		require.NoError(t, err)
		require.False(t, added)
		all, err := s.Since(ctx, time.Time{})
		require.NoError(t, err)
		require.Len(t, all, 1)
		require.Equal(t, "alice", all[0].Actor.Login)
		require.Equal(t, "k1", all[0].Data["body"])
		require.True(t, all[0].At.Equal(at))
		require.Empty(t, all[0].WorkflowRun)
	})
	t.Run("directed event keeps its workflow run", func(t *testing.T) {
		s := newStore(t)
		e := ev("d1", 0)
		e.WorkflowRun = "issue/1"
		_, err := s.Add(ctx, e)
		require.NoError(t, err)
		un, err := s.Unrouted(ctx)
		require.NoError(t, err)
		require.Len(t, un, 1)
		require.Equal(t, "issue/1", un[0].WorkflowRun)
	})
	t.Run("unrouted and mark", func(t *testing.T) {
		s := newStore(t)
		for i, k := range []string{"k1", "k2", "k3"} {
			_, err := s.Add(ctx, ev(k, i))
			require.NoError(t, err)
		}
		require.NoError(t, s.MarkRouted(ctx, "k2"))
		require.NoError(t, s.MarkRouted(ctx, "unknown"))
		un, err := s.Unrouted(ctx)
		require.NoError(t, err)
		require.Equal(t, []string{"k1", "k3"}, keys(un))
	})
	t.Run("since", func(t *testing.T) {
		s := newStore(t)
		for _, e := range []core.Event{ev("late", 10), ev("early", 1), ev("mid", 5)} {
			_, err := s.Add(ctx, e)
			require.NoError(t, err)
		}
		got, err := s.Since(ctx, at.Add(5*time.Minute))
		require.NoError(t, err)
		require.Equal(t, []string{"mid", "late"}, keys(got))
	})
}

func keys(evs []core.Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.DedupeKey)
	}
	return out
}

// RunSubscriptionStore runs the SubscriptionStore battery. Matching
// selects by event type only; match rules are applied by the router.
func RunSubscriptionStore(t *testing.T, newStore func(t *testing.T) core.SubscriptionStore) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("add matching remove", func(t *testing.T) {
		s := newStore(t)
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i2/w/1", WorkflowRunID: "i2", Events: []core.EventFilter{{Type: "github.pr_merged"}, {Type: "github.pr_closed"}}, Since: at}))
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i1/w/1", WorkflowRunID: "i1",
			Events: []core.EventFilter{{Type: "github.pr_merged", Match: map[string]any{"pr": "org/api#1"}}}, Since: at}))
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i3/w/1", WorkflowRunID: "i3", Events: []core.EventFilter{{Type: "jira.comment_added"}}, Since: at}))
		got, err := s.Matching(ctx, core.Event{Type: "github.pr_merged"})
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, "i1/w/1", got[0].ID)
		require.Equal(t, []core.EventFilter{{Type: "github.pr_merged", Match: map[string]any{"pr": "org/api#1"}}}, got[0].Events)
		require.True(t, got[0].Since.Equal(at))
		require.Equal(t, "i2/w/1", got[1].ID)
		require.NoError(t, s.Remove(ctx, "i1/w/1"))
		require.NoError(t, s.Remove(ctx, "i1/w/1"), "remove is idempotent")
		got, err = s.Matching(ctx, core.Event{Type: "github.pr_merged"})
		require.NoError(t, err)
		require.Len(t, got, 1)
		got, err = s.Matching(ctx, core.Event{Type: "github.pr_label_added"})
		require.NoError(t, err)
		require.Empty(t, got)
	})
	t.Run("for workflow run", func(t *testing.T) {
		s := newStore(t)
		filters := []core.EventFilter{{Type: "github.pr_merged", Match: map[string]any{"pr": "org/api#1"}}, {Type: "github.pr_closed"}}
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i1/w/2", WorkflowRunID: "i1", Events: filters, Since: at}))
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i2/w/1", WorkflowRunID: "i2", Events: []core.EventFilter{{Type: "x"}}, Since: at}))
		got, err := s.ForWorkflowRun(ctx, "i1")
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "i1/w/2", got[0].ID)
		require.Equal(t, filters, got[0].Events)
		got, err = s.ForWorkflowRun(ctx, "none")
		require.NoError(t, err)
		require.Empty(t, got)
		require.NoError(t, s.Remove(ctx, "i1/w/2"))
		got, err = s.ForWorkflowRun(ctx, "i1")
		require.NoError(t, err)
		require.Empty(t, got)
	})
	t.Run("all", func(t *testing.T) {
		s := newStore(t)
		l, ok := s.(core.SubscriptionLister)
		require.True(t, ok, "a subscription store lists all subscriptions")
		got, err := l.All(ctx)
		require.NoError(t, err)
		require.Empty(t, got)
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i2/w/1", WorkflowRunID: "i2", Events: []core.EventFilter{{Type: "x"}}, Since: at}))
		require.NoError(t, s.Add(ctx, core.Subscription{ID: "i1/w/1", WorkflowRunID: "i1", Events: []core.EventFilter{{Type: "y"}}, Since: at}))
		got, err = l.All(ctx)
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, "i1/w/1", got[0].ID)
		require.NoError(t, s.Remove(ctx, "i1/w/1"))
		got, err = l.All(ctx)
		require.NoError(t, err)
		require.Len(t, got, 1)
	})
	t.Run("add is idempotent", func(t *testing.T) {
		s := newStore(t)
		sub := core.Subscription{ID: "i1/w/1", WorkflowRunID: "i1", Events: []core.EventFilter{{Type: "github.pr_merged"}}, Since: at}
		require.NoError(t, s.Add(ctx, sub))
		require.NoError(t, s.Add(ctx, sub))
		got, err := s.Matching(ctx, core.Event{Type: "github.pr_merged"})
		require.NoError(t, err)
		require.Len(t, got, 1)
	})
}

// RunCursorStore runs the CursorStore battery.
func RunCursorStore(t *testing.T, newStore func(t *testing.T) core.CursorStore) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := newStore(t)
	_, err := s.Get(ctx, "poll:github")
	require.ErrorIs(t, err, core.ErrNotFound)
	require.NoError(t, s.Put(ctx, core.PollCursor{Name: "poll:github", At: at}))
	require.NoError(t, s.Put(ctx, core.PollCursor{Name: "poll:github", At: at.Add(time.Hour)}))
	require.NoError(t, s.Put(ctx, core.PollCursor{Name: "poll:jira", At: at}))
	c, err := s.Get(ctx, "poll:github")
	require.NoError(t, err)
	require.Equal(t, "poll:github", c.Name)
	require.True(t, c.At.Equal(at.Add(time.Hour)))
}
