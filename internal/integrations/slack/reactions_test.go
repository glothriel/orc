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

func TestReactionsReact(t *testing.T) {
	ctx := context.Background()
	f := fake.New(sysmem.NewClock(time.Unix(1700000000, 0)), "UBOT", "tok", "sec")
	f.AddChannel("C1", "demo")
	f.AddUser("U1", "ann", "")
	ts := f.Post("C1", "U1", "hi", "")
	srv := f.Server()
	defer f.Close()
	r := slack.NewReactions(slack.NewClient(srv.URL, "env:TOK", func(context.Context, string) (string, error) { return "tok", nil }, nil))
	msg := "C1:" + ts

	require.NoError(t, r.React(ctx, msg, "", "eyes"))
	require.Equal(t, []string{"eyes"}, f.Reactions("C1", ts))
	require.NoError(t, r.React(ctx, msg, "", ":eyes:"), "adding twice")
	require.NoError(t, r.React(ctx, msg, "eyes", "white_check_mark"))
	require.Equal(t, []string{"white_check_mark"}, f.Reactions("C1", ts))
	require.NoError(t, r.React(ctx, msg, "eyes", ""), "removing a missing reaction")
	require.NoError(t, r.React(ctx, msg, "", ""))

	require.ErrorIs(t, r.React(ctx, "C1:9.9", "", "eyes"), core.ErrNotFound)
	require.ErrorIs(t, r.React(ctx, "CX:"+ts, "", "eyes"), core.ErrNotFound)
	require.ErrorContains(t, r.React(ctx, msg, "", "no way"), "invalid_name")
	require.Error(t, r.React(ctx, "nocolon", "", "eyes"))
	f.DenyScope("reactions.add")
	require.ErrorContains(t, r.React(ctx, msg, "", "eyes"), "missing_scope")
}
