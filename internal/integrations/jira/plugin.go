package jira

import (
	"context"
	"fmt"
	"strings"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// DefaultPollInterval is how often the source polls when poll_interval is empty.
const DefaultPollInterval = 120 * time.Second

// PluginConfig is the plugins.jira section of orc.yaml.
type PluginConfig struct {
	BaseURL string `yaml:"base_url"`
	// Email, Token and WebhookToken are secret refs, resolved at use.
	Email        string `yaml:"email"`
	Token        string `yaml:"token"`
	BotAccountID string `yaml:"bot_account_id"`
	WebhookToken string `yaml:"webhook_token"`
	JQL          string `yaml:"jql"`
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
func (jiraPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{
		NodeTypes: map[string]core.NodeType{
			"jira.comment": nodes.NewJiraComment(nil),
			"jira.labels":  nodes.NewJiraLabels(nil),
			"jira.fields":  nodes.NewJiraFields(nil),
			"jira.issue":   nodes.NewJiraIssue(nil),
			"jira.search":  nodes.NewJiraSearch(nil),
		},
		HasProjects: true,
		ProxyNames:  []string{ProxyName},
		EventTypes:  eventTypes(),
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
	if j.Email == "" {
		return j, 0, fmt.Errorf("config: plugins.jira.email is required")
	}
	if j.Token == "" {
		return j, 0, fmt.Errorf("config: plugins.jira.token is required")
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
func (jiraPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	j, _, err := checkConfig(dec)
	if err != nil {
		return err
	}
	for _, k := range []struct{ key, ref string }{{"email", j.Email}, {"token", j.Token}, {"webhook_token", j.WebhookToken}} {
		if k.ref == "" {
			continue
		}
		if err := refs.Check(k.ref); err != nil {
			return fmt.Errorf("config: plugins.jira.%s: %w", k.key, err)
		}
	}
	return nil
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
	resolve := func(key, ref string) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			if deps.Secrets == nil {
				return "", fmt.Errorf("jira %s: no secret resolver", key)
			}
			v, err := deps.Secrets.Resolve(ctx, ref)
			if err != nil {
				return "", fmt.Errorf("jira %s: %w", key, err)
			}
			return v, nil
		}
	}
	email, token := resolve("email", j.Email), resolve("token", j.Token)
	creds := func(ctx context.Context) (string, string, error) {
		e, err := email(ctx)
		if err != nil {
			return "", "", err
		}
		t, err := token(ctx)
		return e, t, err
	}
	c := NewClientFunc(j.BaseURL, creds, nil)
	px, err := newProxy(j.BaseURL, creds)
	if err != nil {
		return plugin.Contribution{}, err
	}
	jcfg := Config{BaseURL: j.BaseURL, BotAccountID: j.BotAccountID, JQL: j.JQL}
	if j.WebhookToken != "" {
		jcfg.WebhookTokenFunc = resolve("webhook_token", j.WebhookToken)
	}
	return plugin.Contribution{
		Source:       NewSource(c, jcfg, deps.Clock),
		Differ:       NewDiffer(j.BotAccountID),
		PollInterval: poll,
		Proxies:      map[string]cp.Proxy{ProxyName: px},
		EventTypes:   eventTypes(),
		UI:           uiEntries(),
		NodeTypes: map[string]core.NodeType{
			"jira.comment": nodes.NewJiraComment(NewComments(c)),
			"jira.labels":  nodes.NewJiraLabels(NewIssues(c, j.JQL)),
			"jira.fields":  nodes.NewJiraFields(NewIssues(c, j.JQL)),
			"jira.issue":   nodes.NewJiraIssue(NewIssues(c, j.JQL)),
			"jira.search":  nodes.NewJiraSearch(NewIssues(c, j.JQL)),
		},
		Linkers:    []core.SubjectLinker{NewSubjectLinks(j.BaseURL)},
		Describers: []core.EventDescriber{NewEventDescriptions(j.BaseURL)},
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
