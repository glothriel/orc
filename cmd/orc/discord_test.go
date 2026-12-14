package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/discord"
	"orc/internal/integrations/discord/fake"
	"orc/internal/sys"
)

func TestDiscordPluginEndToEnd(t *testing.T) {
	const guild, bot, user = "1", "900", "700"
	d := fake.New(guild, bot, "tok")
	defer d.Close()
	t.Setenv("DISCORD_TOK", "tok")
	ch := d.AddChannel("general")
	start := d.Post(ch, user, "<@900> please help", bot)
	d.Thread(ch, start.ID, "help")
	d.Post(start.ID, user, "more detail")

	cfg := cpConfig{Plugins: map[string]any{"discord": map[string]any{
		"bot_token": "env:DISCORD_TOK", "guilds": []any{guild}, "api_url": d.URL()}}}
	ints, err := newIntegrations(cfg, sys.NewClock(), nil)
	require.NoError(t, err)
	src, ok := ints.sources.Get("discord")
	require.True(t, ok)
	differ, ok := ints.differs.Get("discord")
	require.True(t, ok)
	require.Len(t, ints.linkers, 1)
	require.NotNil(t, ints.built["discord"].Listen)
	rt := newEventsRuntime(nil, nil, nil, ints, nil, nil, sys.NewClock(), nil)
	require.Len(t, rt.pollers, 1)

	ref := core.EntityRef{Source: "discord", Kind: "thread", ID: guild + ":" + start.ID}
	snap, err := src.Fetch(context.Background(), ref)
	require.NoError(t, err)
	events, err := differ.Diff(nil, snap)
	require.NoError(t, err)
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	require.Contains(t, types, "discord.thread_started")

	_, ok2 := ints.pluginTypes["discord.reply"]
	require.True(t, ok2)
	_, ok3 := ints.pluginTypes["discord.react"]
	require.True(t, ok3)

	replies := discord.NewReplies(discord.NewClient(d.URL(), "env:DISCORD_TOK", func(context.Context, string) (string, error) { return "tok", nil }, sys.NewClock(), nil))
	spec := core.CommentSpec{Target: guild + ":" + start.ID, Body: "**orc** · dev\n\nhi", Marker: "m1"}
	first, err := replies.Upsert(context.Background(), spec)
	require.NoError(t, err)
	again, err := replies.Upsert(context.Background(), spec)
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.Len(t, d.Messages(start.ID), 2)
}

func TestDiscordPluginAbsentWithoutSection(t *testing.T) {
	ints, err := newIntegrations(cpConfig{}, sys.NewClock(), nil)
	require.NoError(t, err)
	for _, typ := range []string{"discord.reply", "discord.create_thread", "discord.react"} {
		_, ok := ints.pluginTypes[typ]
		require.False(t, ok, typ)
	}
	types, err := newNodeTypes(deps{plugins: ints.pluginTypes})
	require.NoError(t, err)
	_, ok := types.Get("discord.react")
	require.False(t, ok)
}
