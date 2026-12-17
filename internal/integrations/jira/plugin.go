package jira

import (
	"context"
	"fmt"
	"net/url"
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
	// BaseURL is the address of the Jira site: the links point at it.
	BaseURL string `yaml:"base_url" doc:"the Jira site, an absolute URL; used for links (<base_url>/browse/<KEY>, event descriptions). Required."`
	// APIURL is the address of the REST API, path allowed (the Atlassian
	// API gateway); default BaseURL.
	APIURL string `yaml:"api_url" doc:"the address of the REST API (poller, nodes, the jira proxy), an absolute URL, path allowed; default base_url. Needed for a token with scopes (see Tokens and scopes)."`
	// Email, Token and WebhookToken are secret refs, resolved at use.
	Email        string `yaml:"email" doc:"ref of the e-mail of the Jira account, resolved on each request. Required."`
	Token        string `yaml:"token" doc:"ref of the API token, resolved on each request. Required."`
	BotAccountID string `yaml:"bot_account_id" doc:"the account id orc writes as. Events by it are marked as a bot's, so a wait does not wake on orc's own comments."`
	WebhookToken string `yaml:"webhook_token" doc:"ref of the secret path token of the webhook URL, resolved on each webhook. Without it every webhook delivery gets 401; polling still works."`
	JQL          string `yaml:"jql" doc:"restricts the issues orc follows, and is the scope of jira.issue and jira.search. Combined as (<jql>) AND updated >= -Nm, so do not add an ORDER BY."`
	// PollInterval is a Go duration (default DefaultPollInterval).
	PollInterval string `yaml:"poll_interval" doc:"Go duration between polls of the event source; default 120s."`
}

type jiraPlugin struct{}

// Plugin returns the jira plugin.
func Plugin() plugin.Plugin { return jiraPlugin{} }

func (jiraPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (jiraPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{
		NodeTypes:        nodeTypes(nil, nil),
		ProxyNames:       []string{ProxyName},
		HasScriptClients: true,
		EventTypes:       eventTypes(),
		UI:               uiEntries(),
		Definitions:      definitions(),
	}
}

// checkConfig decodes the config and checks the keys that need no
// environment.
func checkConfig(dec plugin.Decoder) (PluginConfig, *url.URL, time.Duration, error) {
	// projects is a removed key. It is read first so that the check can
	// reject it with a clear message instead of a generic unknown-field
	// error.
	var removed struct {
		Projects any `yaml:"projects"`
	}
	_ = dec.Decode(&removed)
	var j PluginConfig
	if removed.Projects != nil {
		return j, nil, 0, fmt.Errorf("config: plugins.jira.projects was removed (see docs/migrations/v0.20.0.md)")
	}
	if err := dec.Decode(&j); err != nil {
		return j, nil, 0, err
	}
	if j.BaseURL == "" {
		return j, nil, 0, fmt.Errorf("config: plugins.jira.base_url is required")
	}
	if err := checkAbsoluteURL("base_url", j.BaseURL); err != nil {
		return j, nil, 0, err
	}
	if j.APIURL == "" {
		j.APIURL = j.BaseURL
	} else if err := checkAbsoluteURL("api_url", j.APIURL); err != nil {
		return j, nil, 0, err
	}
	apiURL, _ := url.Parse(j.APIURL)
	if j.Email == "" {
		return j, nil, 0, fmt.Errorf("config: plugins.jira.email is required")
	}
	if j.Token == "" {
		return j, nil, 0, fmt.Errorf("config: plugins.jira.token is required")
	}
	poll := DefaultPollInterval
	if j.PollInterval != "" {
		var err error
		if poll, err = time.ParseDuration(j.PollInterval); err != nil || poll <= 0 {
			return j, nil, 0, fmt.Errorf("config: plugins.jira.poll_interval: %q is not a positive duration", j.PollInterval)
		}
	}
	return j, apiURL, poll, nil
}

// checkAbsoluteURL fails unless v is an absolute URL.
func checkAbsoluteURL(key, v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("config: plugins.jira.%s: %q is not an absolute URL", key, v)
	}
	return nil
}

// Check decodes and statically checks the config.
func (jiraPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	j, _, _, err := checkConfig(dec)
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
	j, apiURL, poll, err := checkConfig(dec)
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
	c := NewClientFunc(j.APIURL, creds, nil)
	c.setAccess(newAccess(deps.Clock))
	px := newProxy(apiURL, creds, c.access.check)
	jcfg := Config{BaseURL: j.BaseURL, BotAccountID: j.BotAccountID, JQL: j.JQL}
	if j.WebhookToken != "" {
		jcfg.WebhookTokenFunc = resolve("webhook_token", j.WebhookToken)
	}
	return plugin.Contribution{
		Source:        NewSource(c, jcfg, deps.Clock),
		Differ:        NewDiffer(j.BotAccountID),
		PollInterval:  poll,
		Proxies:       map[string]cp.Proxy{ProxyName: px},
		ScriptClients: map[string]cp.Proxy{ProxyName: newScriptClient(apiURL, creds)},
		HookSecret:    j.WebhookToken,
		EventTypes:    eventTypes(),
		UI:            uiEntries(),
		NodeTypes:     nodeTypes(NewComments(c), NewIssues(c, j.JQL)),
		Linkers:       []core.SubjectLinker{NewSubjectLinks(j.BaseURL)},
		Describers:    []core.EventDescriber{NewEventDescriptions(j.BaseURL)},
	}, nil
}

// nodeTypes are the node types over the comment and issue boundaries; both
// are nil offline.
func nodeTypes(comments nodes.Comments, issues *Issues) map[string]core.NodeType {
	var rw nodes.JiraIssues
	var rd nodes.JiraReader
	if issues != nil {
		rw, rd = issues, issues
	}
	d := nodeDefs()
	return map[string]core.NodeType{
		"jira.comment": nodes.NewJiraComment(d["jira.comment"], comments),
		"jira.labels":  nodes.NewJiraLabels(d["jira.labels"], rw),
		"jira.fields":  nodes.NewJiraFields(d["jira.fields"], rw),
		"jira.issue":   nodes.NewJiraIssue(d["jira.issue"], rd),
		"jira.search":  nodes.NewJiraSearch(d["jira.search"], rd),
	}
}
