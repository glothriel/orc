package jira

import (
	"fmt"
	"os"
	"strings"
	"time"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// DefaultPollInterval is how often the source polls when poll_interval is empty.
const DefaultPollInterval = 120 * time.Second

// PluginConfig is the plugins.jira section of orc.yaml.
type PluginConfig struct {
	BaseURL         string `yaml:"base_url"`
	EmailEnv        string `yaml:"email_env"`
	TokenEnv        string `yaml:"token_env"`
	BotAccountID    string `yaml:"bot_account_id"`
	WebhookTokenEnv string `yaml:"webhook_token_env"`
	JQL             string `yaml:"jql"`
	// PollInterval is a Go duration (default DefaultPollInterval).
	PollInterval string `yaml:"poll_interval"`
	// Projects maps a Jira project key to its allowed repositories.
	Projects map[string][]string `yaml:"projects"`
}

type jiraPlugin struct{}

// Plugin returns the jira plugin.
func Plugin() plugin.Plugin { return jiraPlugin{} }

func (jiraPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (jiraPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{
		NodeTypes:   map[string]core.NodeType{"jira.comment": nodes.NewJiraComment(nil)},
		HasProjects: true,
		UI:          uiEntries(),
	}
}

// checkConfig decodes the config and checks the keys that need no
// environment.
func checkConfig(dec plugin.Decoder) (PluginConfig, time.Duration, error) {
	var j PluginConfig
	if err := dec.Decode(&j); err != nil {
		return j, 0, err
	}
	if j.BaseURL == "" {
		return j, 0, fmt.Errorf("config: plugins.jira.base_url is required")
	}
	poll := DefaultPollInterval
	if j.PollInterval != "" {
		var err error
		if poll, err = time.ParseDuration(j.PollInterval); err != nil || poll <= 0 {
			return j, 0, fmt.Errorf("config: plugins.jira.poll_interval: %q is not a positive duration", j.PollInterval)
		}
	}
	for project, repos := range j.Projects {
		for _, r := range repos {
			if err := core.CheckRepoPattern(r); err != nil {
				return j, 0, fmt.Errorf("config: plugins.jira.projects.%s: %w", project, err)
			}
		}
	}
	return j, poll, nil
}

// Check decodes and statically checks the config.
func (jiraPlugin) Check(dec plugin.Decoder, _ *secret.Checker) error {
	_, _, err := checkConfig(dec)
	return err
}

// GitFiles is nil: jira has no git host.
func (jiraPlugin) GitFiles(plugin.PluginDeps, plugin.Decoder) (nodes.RepoFiles, error) {
	return nil, nil
}

func (jiraPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	j, poll, err := checkConfig(dec)
	if err != nil {
		return plugin.Contribution{}, err
	}
	email, err := env("email_env", j.EmailEnv, true)
	if err != nil {
		return plugin.Contribution{}, err
	}
	token, err := env("token_env", j.TokenEnv, true)
	if err != nil {
		return plugin.Contribution{}, err
	}
	hook, err := env("webhook_token_env", j.WebhookTokenEnv, false)
	if err != nil {
		return plugin.Contribution{}, err
	}
	c := NewClient(j.BaseURL, email, token, nil)
	jcfg := Config{BaseURL: j.BaseURL, Email: email, Token: token, BotAccountID: j.BotAccountID, WebhookToken: hook, JQL: j.JQL}
	return plugin.Contribution{
		Source:       NewSource(c, jcfg, deps.Clock),
		Differ:       NewDiffer(j.BotAccountID),
		PollInterval: poll,
		UI:           uiEntries(),
		NodeTypes:    map[string]core.NodeType{"jira.comment": nodes.NewJiraComment(NewComments(c))},
		Linkers:      []core.SubjectLinker{NewSubjectLinks(j.BaseURL)},
		Projects: &plugin.ProjectCatalog{
			Repos: func(project string) ([]string, bool) {
				repos, ok := j.Projects[project]
				return repos, ok
			},
			Project: func(subject string) (string, bool) {
				key, ok := strings.CutPrefix(subject, SourceName+":")
				if !ok {
					return "", false
				}
				project, _, _ := strings.Cut(key, "-")
				return project, project != ""
			},
		},
	}, nil
}

// env reads the environment variable named by a plugins.jira key.
func env(key, name string, required bool) (string, error) {
	if name == "" {
		if required {
			return "", fmt.Errorf("config: plugins.jira.%s is required", key)
		}
		return "", nil
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: plugins.jira.%s: environment variable %s is not set", key, name)
	}
	return v, nil
}
