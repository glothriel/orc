package discord_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/discord"
	"orc/internal/integrations/discord/fake"
	sysmem "orc/internal/sys/memory"
)

func TestReactionsReact(t *testing.T) {
	ctx := context.Background()
	f := fake.New("G1", "BOT", "tok")
	defer f.Close()
	ch := f.AddChannel("general")
	m := f.Post(ch, "U1", "hi")
	c := discord.NewClient(f.URL(), "env:T", func(context.Context, string) (string, error) { return "tok", nil }, sysmem.NewClock(time.Unix(1700000000, 0)), nil)
	r := discord.NewReactions(c)
	msg := ch + ":" + m.ID

	require.NoError(t, r.React(ctx, msg, "", "👀"))
	require.Equal(t, []string{"👀"}, f.Reactions(ch, m.ID))
	require.NoError(t, r.React(ctx, msg, "", "👀"), "adding twice")
	require.NoError(t, r.React(ctx, msg, "👀", "party:123456"))
	require.Equal(t, []string{"party:123456"}, f.Reactions(ch, m.ID))
	require.NoError(t, r.React(ctx, msg, "👀", ""), "removing a missing reaction")
	require.NoError(t, r.React(ctx, msg, "", ""))

	err := r.React(ctx, ch+":999999", "", "👀")
	require.ErrorIs(t, err, core.ErrNotFound)
	var ae *discord.APIError
	require.True(t, errors.As(err, &ae))
	require.Equal(t, 10008, ae.Code)
	require.Error(t, r.React(ctx, "nocolon", "", "👀"))

	f.DenyReactions()
	err = r.React(ctx, msg, "", "👀")
	require.True(t, errors.As(err, &ae))
	require.Equal(t, 50013, ae.Code)
}
