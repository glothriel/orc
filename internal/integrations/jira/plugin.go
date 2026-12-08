package jira

import (
	"fmt"
	"os"
	"strings"
	"time"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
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

func (jiraPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	var j PluginConfig
	if err := dec.Decode(&j); err != nil {
		return plugin.Contribution{}, err
	}
	if j.BaseURL == "" {
		return plugin.Contribution{}, fmt.Errorf("config: plugins.jira.base_url is required")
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
	poll := DefaultPollInterval
	if j.PollInterval != "" {
		if poll, err = time.ParseDuration(j.PollInterval); err != nil || poll <= 0 {
			return plugin.Contribution{}, fmt.Errorf("config: plugins.jira.poll_interval: %q is not a positive duration", j.PollInterval)
		}
	}
	for project, repos := range j.Projects {
		for _, r := range repos {
			if err := core.CheckRepoPattern(r); err != nil {
				return plugin.Contribution{}, fmt.Errorf("config: plugins.jira.projects.%s: %w", project, err)
			}
		}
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
