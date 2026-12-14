package discord

import (
	"context"
	"fmt"
	"time"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// PollInterval is how often the source refetches the subscribed threads.
const PollInterval = 60 * time.Second

// PluginConfig is the plugins.discord section of orc.yaml.
type PluginConfig struct {
	APIURL   string   `yaml:"api_url" doc:"the Discord REST API address; default https://discord.com/api/v10. Point it at a fake Discord in development."`
	BotToken string   `yaml:"bot_token" doc:"ref of the bot token, resolved on each request. Required."`
	Guilds   []string `yaml:"guilds" doc:"ids of the servers orc serves. Required, not empty."`
	Channels []string `yaml:"channels" doc:"allowlist of channel ids; unset allows all. A thread is allowed by its parent channel."`
	Users    []string `yaml:"users" doc:"allowlist of user ids; unset allows all."`
}

type discordPlugin struct{}

// Plugin returns the discord plugin.
func Plugin() plugin.Plugin { return discordPlugin{} }

func (discordPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (discordPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{NodeTypes: nodeTypes(nil, nil, nil), EventTypes: eventTypes(), UI: uiEntries(), Definitions: definitions()}
}

// Check decodes the config strictly.
func (discordPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	var d PluginConfig
	if err := cfg.Decode(&d); err != nil {
		return err
	}
	return d.check(refs)
}

// check requires the bot token ref and at least one guild.
func (d PluginConfig) check(refs *secret.Checker) error {
	if d.BotToken == "" {
		return fmt.Errorf("config: plugins.discord.bot_token is required")
	}
	if err := refs.Check(d.BotToken); err != nil {
		return fmt.Errorf("config: plugins.discord.bot_token: %w", err)
	}
	if len(d.Guilds) == 0 {
		return fmt.Errorf("config: plugins.discord.guilds is required")
	}
	return nil
}

// GitFiles is nil: discord has no git host.
func (discordPlugin) GitFiles(plugin.PluginDeps, plugin.Decoder) (nodes.RepoFiles, error) {
	return nil, nil
}

func (discordPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var d PluginConfig
	if err := cfg.Decode(&d); err != nil {
		return plugin.Contribution{}, err
	}
	if d.BotToken == "" || len(d.Guilds) == 0 {
		return plugin.Contribution{}, d.check(secret.NewChecker(nil, nil))
	}
	resolve := Resolve(func(ctx context.Context, ref string) (string, error) {
		return deps.Secrets.Resolve(ctx, ref)
	})
	dcfg := Config{APIURL: d.APIURL, BotToken: d.BotToken, Resolve: resolve, Guilds: d.Guilds, Channels: d.Channels, Users: d.Users}
	c := NewClient(d.APIURL, d.BotToken, resolve, deps.Clock, nil)
	l := NewListener(dcfg, c, deps.Clock, deps.Logger)
	return plugin.Contribution{
		Source:       NewSource(c, dcfg, deps.Clock),
		Differ:       NewDiffer(dcfg),
		PollInterval: PollInterval,
		Listen:       l.Run,
		NodeTypes:    nodeTypes(NewReplies(c), NewThreads(c), NewReactions(c)),
		Linkers:      []core.SubjectLinker{NewSubjectLinks()},
		EventTypes:   eventTypes(),
		UI:           uiEntries(),
	}, nil
}

// nodeTypes are the node types over the reply, thread and reaction
// boundaries; all are nil offline.
func nodeTypes(replies, threads nodes.Comments, reactions nodes.Reactions) map[string]core.NodeType {
	d := nodeDefs()
	return map[string]core.NodeType{
		"discord.reply":         nodes.NewDiscordReply(d["discord.reply"], replies),
		"discord.create_thread": nodes.NewDiscordCreateThread(d["discord.create_thread"], threads),
		"discord.react":         nodes.NewDiscordReact(d["discord.react"], reactions),
	}
}
