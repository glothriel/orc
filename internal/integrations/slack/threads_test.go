package slack_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/slack"
	"orc/internal/integrations/slack/fake"
	sysmem "orc/internal/sys/memory"
)

func TestThreadsUpsert(t *testing.T) {
	ctx := context.Background()
	f := fake.New(sysmem.NewClock(time.Unix(1700000000, 0)), "UBOT", "tok", "sec")
	f.AddChannel("C1", "demo")
	srv := f.Server()
	defer f.Close()
	th := slack.NewThreads(slack.NewClient(srv.URL, "env:TOK", func(context.Context, string) (string, error) { return "tok", nil }, nil))

	got, err := th.Upsert(ctx, core.CommentSpec{Target: "C1", Marker: "m1", Body: "hello"})
	require.NoError(t, err)
	msgs, ok := f.Thread("C1", got.ID)
	require.True(t, ok)
	require.Len(t, msgs, 1)
	require.Equal(t, "hello", msgs[0].Text)

	again, err := th.Upsert(ctx, core.CommentSpec{Target: "C1", Marker: "m1", Body: "changed"})
	require.NoError(t, err)
	require.Equal(t, got, again, "the marker finds the thread")
	msgs, _ = f.Thread("C1", got.ID)
	require.Len(t, msgs, 1)

	other, err := th.Upsert(ctx, core.CommentSpec{Target: "C1", Marker: "m2", Body: "second"})
	require.NoError(t, err)
	require.NotEqual(t, got.ID, other.ID)

	_, err = th.Upsert(ctx, core.CommentSpec{Target: "CX", Marker: "m"})
	require.ErrorIs(t, err, core.ErrNotFound)
}
