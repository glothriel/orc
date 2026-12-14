package discord_test

import (
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/integrations/discord"
	"orc/internal/plugin"
	"orc/internal/secret"
	"orc/internal/sys"
)

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func TestPluginContract(t *testing.T) {
	built, err := discord.Plugin().Build(
		plugin.PluginDeps{Clock: sys.NewClock(), Secrets: secret.NewResolver(sys.NewClock())},
		yamlDecoder("{bot_token: 'env:DISCORD_TOK', guilds: ['1']}"))
	require.NoError(t, err)
	plugin.TestPlugin(t, discord.Plugin(), built)
	require.Equal(t, discord.PollInterval, built.PollInterval)
	require.NotNil(t, built.Listen)
	require.Contains(t, built.NodeTypes, "discord.reply")
	require.Len(t, built.Linkers, 1)
}

func TestPluginConfigErrors(t *testing.T) {
	for _, tc := range []struct{ name, cfg, want string }{
		{"token", "{guilds: ['1']}", "plugins.discord.bot_token is required"},
		{"guilds", "{bot_token: 'env:T'}", "plugins.discord.guilds is required"},
		{"bare token", "{bot_token: T, guilds: ['1']}", "plugins.discord.bot_token"},
		{"unknown key", "{bot_token: 'env:T', guilds: ['1'], nope: 1}", "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := discord.Plugin().Check(yamlDecoder(tc.cfg), secret.NewChecker(nil, nil))
			require.ErrorContains(t, err, tc.want)
			if tc.name != "bare token" {
				_, err = discord.Plugin().Build(plugin.PluginDeps{}, yamlDecoder(tc.cfg))
				require.Error(t, err)
			}
		})
	}
	require.NoError(t, discord.Plugin().Check(yamlDecoder("{bot_token: 'env:T', guilds: ['1']}"), secret.NewChecker(nil, nil)))
}
