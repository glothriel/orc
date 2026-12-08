package slack

import (
	"fmt"
	"os"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// PluginConfig is the plugins.slack section of orc.yaml. The Slack source
// has no poll interval: threads are read when a webhook names them.
type PluginConfig struct {
	APIURL           string   `yaml:"api_url"`
	BotTokenEnv      string   `yaml:"bot_token_env"`
	SigningSecretEnv string   `yaml:"signing_secret_env"`
	Channels         []string `yaml:"channels"`
	Users            []string `yaml:"users"`
}

type slackPlugin struct{}

// Plugin returns the slack plugin.
func Plugin() plugin.Plugin { return slackPlugin{} }

func (slackPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (slackPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{NodeTypes: map[string]core.NodeType{
		"slack.reply":         nodes.NewSlackReply(nil),
		"slack.create_thread": nodes.NewSlackCreateThread(nil),
	}, UI: uiEntries()}
}

// Check decodes the config strictly.
func (slackPlugin) Check(cfg plugin.Decoder, _ *secret.Checker) error {
	var s PluginConfig
	return cfg.Decode(&s)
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
	token, err := env("bot_token_env", s.BotTokenEnv)
	if err != nil {
		return plugin.Contribution{}, err
	}
	secret, err := env("signing_secret_env", s.SigningSecretEnv)
	if err != nil {
		return plugin.Contribution{}, err
	}
	scfg := Config{APIURL: s.APIURL, BotToken: token, SigningSecret: secret, Channels: s.Channels, Users: s.Users}
	c := NewClient(s.APIURL, token, nil)
	return plugin.Contribution{
		Source: NewSource(c, scfg, deps.Clock),
		Differ: NewDiffer(scfg),
		NodeTypes: map[string]core.NodeType{
			"slack.reply":         nodes.NewSlackReply(NewReplies(c)),
			"slack.create_thread": nodes.NewSlackCreateThread(NewThreads(c)),
		},
		Linkers: []core.SubjectLinker{NewSubjectLinks()},
		UI:      uiEntries(),
	}, nil
}

// env reads a required environment variable named by a plugins.slack key.
func env(key, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("config: plugins.slack.%s is required", key)
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: plugins.slack.%s: environment variable %s is not set", key, name)
	}
	return v, nil
}
