package nodes_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

type threadComments struct {
	got []core.CommentSpec
	err error
}

func (r *threadComments) Upsert(_ context.Context, s core.CommentSpec) (core.Comment, error) {
	r.got = append(r.got, s)
	return core.Comment{ID: "1:22", URL: "u"}, r.err
}

func TestDiscordReplyExecute(t *testing.T) {
	ctx := context.Background()
	rc := &recordComments{}
	n := nodes.NewDiscordReply(dcdef("discord.reply"), rc)
	out, err := n.Execute(ctx, intCtx(t, "discord:1:22", nil), spec("discord.reply", map[string]any{"as": "planner", "body": "Hi"}))
	require.NoError(t, err)
	declared(t, dcdef("discord.reply"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, core.CommentSpec{Target: "1:22", Marker: "inst/n/2", Body: "**orc** · planner\n\nHi"}, rc.got[0])
	_, err = n.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("discord.reply", map[string]any{"thread": "discord:3:4", "body": "x"}))
	require.NoError(t, err)
	require.Equal(t, "3:4", rc.got[1].Target)
	require.Equal(t, "x", rc.got[1].Body)
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("discord.reply", map[string]any{"body": "x"}))
	require.Error(t, err, "no thread")
	rc.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "discord:1:22", nil), spec("discord.reply", map[string]any{"body": "x"}))
	require.Error(t, err)
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))
}

func TestDiscordCreateThreadExecute(t *testing.T) {
	ctx := context.Background()
	rc := &threadComments{}
	n := nodes.NewDiscordCreateThread(dcdef("discord.create_thread"), rc)
	out, err := n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("discord.create_thread", map[string]any{"channel": "9", "as": "planner", "body": "Hi"}))
	require.NoError(t, err)
	declared(t, dcdef("discord.create_thread"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "1:22", out.Output["thread"])
	require.Equal(t, "22", out.Output["id"])
	require.Equal(t, core.CommentSpec{Target: "9", Marker: "inst/n/2", Body: "**orc** · planner\n\nHi"}, rc.got[0])
	require.Equal(t, []string{"done", "failed"}, n.Ports(spec("x", nil)))
	require.NotEmpty(t, n.Validate(spec("discord.create_thread", map[string]any{"body": "x"}), vc(t)), "channel is required")
	rc.err = errors.New("boom")
	_, err = n.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("discord.create_thread", map[string]any{"channel": "9", "body": "x"}))
	require.Error(t, err)
}
