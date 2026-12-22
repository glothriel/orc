package nodes_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

type fakeFeed struct{ last core.FeedQuery }

func (f *fakeFeed) Items(_ context.Context, q core.FeedQuery) (core.FeedPage, error) {
	f.last = q
	switch q.Feed {
	case "boom":
		return core.FeedPage{}, errors.New("status 500")
	case "empty":
		return core.FeedPage{}, nil
	}
	return core.FeedPage{Items: []core.FeedItem{{ID: "a", Categories: []string{"x"}}}, Truncated: true}, nil
}

func TestFeedItemsExecute(t *testing.T) {
	ctx := context.Background()
	f := &fakeFeed{}
	typ := nodes.NewFeedItems(fddef("feed.items"), f)

	out, err := typ.Execute(ctx, intCtx(t, "", nil), spec("feed.items", map[string]any{"feed": "r"}))
	require.NoError(t, err)
	declared(t, fddef("feed.items"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Len(t, out.Output["items"], 1)
	require.Equal(t, true, out.Output["truncated"])
	require.Equal(t, core.FeedQuery{Feed: "r", Limit: 50}, f.last)

	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("feed.items", map[string]any{
		"feed": "r", "id": "a", "limit": 200, "since": "2024-01-02T03:04:05Z"}))
	require.NoError(t, err)
	require.Equal(t, core.FeedQuery{Feed: "r", ID: "a", Limit: 200,
		Since: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)}, f.last)

	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("feed.items", map[string]any{"feed": "empty"}))
	require.NoError(t, err)
	require.Equal(t, "done", out.Port)
	require.Equal(t, []any{}, out.Output["items"])
	require.Equal(t, false, out.Output["truncated"])

	for name, a := range map[string]map[string]any{
		"fetch error":   {"feed": "boom"},
		"bad since":     {"feed": "r", "since": "yesterday"},
		"limit too big": {"feed": "r", "limit": 201},
	} {
		_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("feed.items", a))
		require.Error(t, err, name)
	}
}

func TestFeedItemsValidate(t *testing.T) {
	typ := nodes.NewFeedItems(fddef("feed.items"), nil)
	require.Empty(t, typ.Validate(spec("feed.items", map[string]any{
		"feed": "r", "since": "2024-01-02T03:04:05+02:00", "id": "x", "limit": 1}), vc(t)))
	require.Empty(t, typ.Validate(spec("feed.items", map[string]any{
		"feed": "r", "since": "{{ event.published }}", "limit": "{{ 5 }}"}), vc(t)))
	for name, a := range map[string]map[string]any{
		"no feed":   {},
		"since":     {"feed": "r", "since": "2024-01-02"},
		"limit 0":   {"feed": "r", "limit": 0},
		"limit 201": {"feed": "r", "limit": 201},
		"unknown":   {"feed": "r", "x": 1},
	} {
		require.NotEmpty(t, typ.Validate(spec("feed.items", a), vc(t)), name)
	}
}
