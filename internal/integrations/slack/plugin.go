package slack

import (
	"context"
	"fmt"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// PluginConfig is the plugins.slack section of orc.yaml. The Slack source
// has no poll interval: threads are read when a webhook names them.
type PluginConfig struct {
	APIURL        string   `yaml:"api_url"`
	BotToken      string   `yaml:"bot_token"`
	SigningSecret string   `yaml:"signing_secret"`
	Channels      []string `yaml:"channels"`
	Users         []string `yaml:"users"`
}

type slackPlugin struct{}

// Plugin returns the slack plugin.
func Plugin() plugin.Plugin { return slackPlugin{} }

func (slackPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (slackPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{NodeTypes: map[string]core.NodeType{
		"slack.reply":         nodes.NewSlackReply(nil),
		"slack.create_thread": nodes.NewSlackCreateThread(nil),
	}, EventTypes: eventTypes(), UI: uiEntries()}
}

// Check decodes the config strictly.
func (slackPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	var s PluginConfig
	if err := cfg.Decode(&s); err != nil {
		return err
	}
	return s.check(refs)
}

// check requires both refs and validates them.
func (s PluginConfig) check(refs *secret.Checker) error {
	for _, k := range []struct{ key, ref string }{{"bot_token", s.BotToken}, {"signing_secret", s.SigningSecret}} {
		if k.ref == "" {
			return fmt.Errorf("config: plugins.slack.%s is required", k.key)
		}
		if err := refs.Check(k.ref); err != nil {
			return fmt.Errorf("config: plugins.slack.%s: %w", k.key, err)
		}
	}
	return nil
}

// GitFiles is nil: slack has no git host.
func (slackPlugin) GitFiles(plugin.PluginDeps, plugin.Decoder) (nodes.RepoFiles, error) {
	return nil, nil
}

func (slackPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var s PluginConfig
	if err := cfg.Decode(&s); err != nil {
		return plugin.Contribution{}, err
	}
	if s.BotToken == "" || s.SigningSecret == "" {
		return plugin.Contribution{}, s.check(secret.NewChecker(nil, nil))
	}
	resolve := Resolve(func(ctx context.Context, ref string) (string, error) {
		return deps.Secrets.Resolve(ctx, ref)
	})
	scfg := Config{APIURL: s.APIURL, BotToken: s.BotToken, SigningSecret: s.SigningSecret, Resolve: resolve, Channels: s.Channels, Users: s.Users}
	c := NewClient(s.APIURL, s.BotToken, resolve, nil)
	return plugin.Contribution{
		Source: NewSource(c, scfg, deps.Clock),
		Differ: NewDiffer(scfg),
		NodeTypes: map[string]core.NodeType{
			"slack.reply":         nodes.NewSlackReply(NewReplies(c)),
			"slack.create_thread": nodes.NewSlackCreateThread(NewThreads(c)),
		},
		Linkers:    []core.SubjectLinker{NewSubjectLinks()},
		EventTypes: eventTypes(),
		UI:         uiEntries(),
	}, nil
}
