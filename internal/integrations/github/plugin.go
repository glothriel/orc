package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
	"orc/internal/plugin"
)

const (
	// DefaultPollInterval is how often the source polls when poll_interval is empty.
	DefaultPollInterval = 60 * time.Second
	// DefaultCloneURL is the base of clone URLs of the git host.
	DefaultCloneURL = "https://github.com"
	// DefaultActionsURL is the API of the egress kind github:actions without url.
	DefaultActionsURL = "https://api.github.com"
	// ActionsKind is the egress kind of job lists and job logs.
	ActionsKind = SourceName + ":actions"

	// appLookupTimeout bounds the GitHub App bot login lookup at start.
	appLookupTimeout = 30 * time.Second
)

// PluginConfig is the plugins.github section of orc.yaml.
type PluginConfig struct {
	APIURL   string `yaml:"api_url"`
	TokenEnv string `yaml:"token_env"`
	// AppIDEnv and PrivateKeyEnv name the variables of the GitHub App
	// credential (numeric ID, PEM private key), instead of token_env.
	AppIDEnv         string   `yaml:"app_id_env"`
	PrivateKeyEnv    string   `yaml:"private_key_env"`
	BotLogin         string   `yaml:"bot_login"`
	WebhookSecretEnv string   `yaml:"webhook_secret_env"`
	Repos            []string `yaml:"repos"`
	// DeleteBranches are the only branches github.branch.delete may delete
	// (names or prefix/*), in the repositories of repos. Empty: the node
	// always fails. Keep default branches out.
	DeleteBranches []string `yaml:"delete_branches"`
	// PollInterval is a Go duration (default DefaultPollInterval).
	PollInterval string `yaml:"poll_interval"`
	// Trusted decides whose comments and reviews reach workflows.
	Trusted TrustedConfig `yaml:"trusted"`
}

// TrustedConfig is plugins.github.trusted: listed logins, and anyone with
// at least the given repository permission (default write).
type TrustedConfig struct {
	Logins     []string `yaml:"logins"`
	Permission string   `yaml:"permission"`
}

// actionsOptions are the own keys of an egress entry of kind github:actions.
type actionsOptions struct {
	URL   string   `yaml:"url"`
	Repos []string `yaml:"repos"`
}

type githubPlugin struct{}

// Plugin returns the github plugin.
func Plugin() plugin.Plugin { return githubPlugin{} }

func (githubPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (githubPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{
		NodeTypes:  nodeTypes(nil, plugin.PluginDeps{}),
		HasGitHost: true,
		UI:         uiEntries(),
	}
}

type boundaries struct {
	prs         nodes.PullRequests
	closers     nodes.Closer
	branches    nodes.Branches
	comments    nodes.Comments
	files       nodes.RepoFiles
	issueLabels nodes.IssueLabels
}

func nodeTypes(b *boundaries, deps plugin.PluginDeps) map[string]core.NodeType {
	if b == nil {
		b = &boundaries{}
	}
	return map[string]core.NodeType{
		"github.pr":            nodes.NewGitHubPR(b.prs, b.files, deps.Manifests, deps.ParseManifest),
		"github.comment":       nodes.NewGitHubComment(b.comments),
		"github.labels":        nodes.NewGitHubLabels(b.issueLabels),
		"github.branch.delete": nodes.NewGitHubBranchDelete(b.branches),
		"github.close":         nodes.NewGitHubClose(b.closers),
		"github.merge":         nodes.NewGitHubMerge(b.prs, b.files, deps.Manifests, deps.ParseManifest),
	}
}

// checkConfig decodes the config and checks the keys that need no
// environment.
func checkConfig(dec plugin.Decoder) (PluginConfig, time.Duration, error) {
	var g PluginConfig
	if err := dec.Decode(&g); err != nil {
		return g, 0, err
	}
	for _, r := range g.Repos {
		if err := core.CheckRepoPattern(r); err != nil {
			return g, 0, fmt.Errorf("config: plugins.github.repos: %w", err)
		}
	}
	if p := g.Trusted.Permission; p != "" {
		if _, ok := PermissionRank(p); !ok {
			return g, 0, fmt.Errorf("config: plugins.github.trusted.permission: %q is not one of read, triage, write, maintain, admin", p)
		}
	}
	if err := checkDeleteBranches(g.DeleteBranches); err != nil {
		return g, 0, fmt.Errorf("config: plugins.github.delete_branches: %w", err)
	}
	poll := DefaultPollInterval
	if g.PollInterval != "" {
		var err error
		if poll, err = time.ParseDuration(g.PollInterval); err != nil || poll <= 0 {
			return g, 0, fmt.Errorf("config: plugins.github.poll_interval: %q is not a positive duration", g.PollInterval)
		}
	}
	hasApp := g.AppIDEnv != "" || g.PrivateKeyEnv != ""
	switch {
	case hasApp && g.TokenEnv != "":
		return g, 0, fmt.Errorf("config: plugins.github.token_env and plugins.github.app_id_env/plugins.github.private_key_env are mutually exclusive")
	case (g.AppIDEnv == "") != (g.PrivateKeyEnv == "") && g.TokenEnv == "":
		return g, 0, fmt.Errorf("config: plugins.github.app_id_env and plugins.github.private_key_env must be set together")
	case !hasApp && g.TokenEnv == "":
		return g, 0, fmt.Errorf("config: plugins.github needs a credential: token_env, or app_id_env and private_key_env")
	case hasApp && len(g.Repos) == 0:
		return g, 0, fmt.Errorf("config: plugins.github.app_id_env needs plugins.github.repos (the installation is looked up through the first one: its repository, or its organization for org/*)")
	}
	return g, poll, nil
}

// Check decodes and statically checks the config.
func (githubPlugin) Check(dec plugin.Decoder) error {
	_, _, err := checkConfig(dec)
	return err
}

// GitFiles builds only the repository file reader: it needs the
// credential, not the webhook secret.
func (githubPlugin) GitFiles(deps plugin.PluginDeps, dec plugin.Decoder) (nodes.RepoFiles, error) {
	g, _, err := checkConfig(dec)
	if err != nil {
		return nil, err
	}
	c, _, _, err := newClient(&g, deps.Clock, false)
	if err != nil {
		return nil, err
	}
	return NewRepoFiles(c), nil
}

func (githubPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	g, poll, err := checkConfig(dec)
	if err != nil {
		return plugin.Contribution{}, err
	}
	c, tokens, botLogin, err := newClient(&g, deps.Clock, true)
	if err != nil {
		return plugin.Contribution{}, err
	}
	secret, err := optionalEnv("webhook_secret_env", g.WebhookSecretEnv)
	if err != nil {
		return plugin.Contribution{}, err
	}
	gcfg := Config{APIURL: g.APIURL, BotLogin: botLogin, WebhookSecret: secret, Repos: g.Repos,
		Trusted: Trusted{Logins: g.Trusted.Logins, Permission: g.Trusted.Permission}}
	files := NewRepoFiles(c)
	b := &boundaries{prs: NewPullRequests(c), closers: NewClosers(c), branches: NewBranches(c, deleteRule(g.Repos, g.DeleteBranches)),
		comments: NewComments(c), files: files, issueLabels: NewIssueLabels(c)}
	labels := NewLabels(c, g.Repos)
	return plugin.Contribution{
		Source:          NewSource(c, gcfg, deps.Clock),
		Differ:          NewDiffer(botLogin),
		PollInterval:    poll,
		NodeTypes:       nodeTypes(b, deps),
		Linkers:         []core.SubjectLinker{SubjectLinks{}},
		EgressKinds:     map[string]plugin.EgressKind{ActionsKind: actionsKind(tokens.Token, g.Repos)},
		ScriptFunctions: map[string]cp.ScriptFunc{"github.token": tokenFunc(tokens)},
		GitHost:         &plugin.GitHost{CloneURL: DefaultCloneURL, Token: tokens.Token, Repos: g.Repos, Files: files},
		UI:              uiEntries(),
		OnWorkflows:     func(ctx context.Context, defs []core.Workflow) { ensureLabels(ctx, labels, defs, deps.Logger) },
	}, nil
}

// tokenFunc is the script function github.token(): the App installation
// token or the personal access token, refreshed with the request's ctx.
func tokenFunc(tokens TokenSource) cp.ScriptFunc {
	return func(ctx context.Context, _ []any) (any, error) {
		return tokens.Token(ctx)
	}
}

// actionsKind builds the upstream of the egress kind github:actions: the
// jobs and job logs of GitHub workflow runs, with the plugin's token.
func actionsKind(token cp.Credential, pluginRepos []string) plugin.EgressKind {
	return func(opts plugin.Decoder) (cp.Upstream, error) {
		var o actionsOptions
		if err := opts.Decode(&o); err != nil {
			return nil, err
		}
		raw := o.URL
		if raw == "" {
			raw = DefaultActionsURL
		}
		base, err := url.Parse(raw)
		if err != nil || base.Scheme == "" || base.Host == "" {
			return nil, fmt.Errorf("url: %q is not an absolute URL", raw)
		}
		repos := o.Repos
		if len(repos) == 0 {
			repos = pluginRepos
		}
		if len(repos) == 0 {
			return nil, fmt.Errorf("no repositories (repos, or plugins.github.repos)")
		}
		for _, r := range repos {
			if err := core.CheckRepoPattern(r); err != nil {
				return nil, fmt.Errorf("repos: %w", err)
			}
		}
		return cp.ActionsUpstream{Base: base, Token: token, Repos: repos}, nil
	}
}

// labelEnsurer installs labels in repositories.
type labelEnsurer interface {
	Ensure(ctx context.Context, names []string) error
}

// ensureLabels installs the union of the labels of defs in the repositories;
// a failure is a warning, startup continues.
func ensureLabels(ctx context.Context, l labelEnsurer, defs []core.Workflow, logger *slog.Logger) {
	seen := map[string]bool{}
	var names []string
	for _, d := range defs {
		for _, n := range d.Labels {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return
	}
	if err := l.Ensure(ctx, names); err != nil && logger != nil {
		logger.Warn("installing labels failed", "err", err)
	}
}

func envValue(key, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("config: plugins.github.%s is required", key)
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: plugins.github.%s: environment variable %s is not set", key, name)
	}
	return v, nil
}

func optionalEnv(key, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	return envValue(key, name)
}

// newClient returns the REST client of the config (token_env: a personal
// access token; app_id_env and private_key_env: a GitHub App installation),
// its token source and the bot login (bot_login, or <app slug>[bot] for an
// App without one).
func newClient(g *PluginConfig, clock core.Clock, lookupBot bool) (*Client, TokenSource, string, error) {
	hasApp := g.AppIDEnv != "" || g.PrivateKeyEnv != ""
	switch {
	case hasApp && g.TokenEnv != "":
		return nil, nil, "", fmt.Errorf("config: plugins.github.token_env and plugins.github.app_id_env/plugins.github.private_key_env are mutually exclusive")
	case (g.AppIDEnv == "") != (g.PrivateKeyEnv == "") && g.TokenEnv == "":
		return nil, nil, "", fmt.Errorf("config: plugins.github.app_id_env and plugins.github.private_key_env must be set together")
	case !hasApp && g.TokenEnv == "":
		return nil, nil, "", fmt.Errorf("config: plugins.github needs a credential: token_env, or app_id_env and private_key_env")
	case !hasApp:
		token, err := envValue("token_env", g.TokenEnv)
		if err != nil {
			return nil, nil, "", err
		}
		return NewClient(g.APIURL, token, nil), StaticToken(token), g.BotLogin, nil
	case len(g.Repos) == 0:
		return nil, nil, "", fmt.Errorf("config: plugins.github.app_id_env needs plugins.github.repos (the installation is looked up through the first one: its repository, or its organization for org/*)")
	}
	id, err := envValue("app_id_env", g.AppIDEnv)
	if err != nil {
		return nil, nil, "", err
	}
	pemText, err := envValue("private_key_env", g.PrivateKeyEnv)
	if err != nil {
		return nil, nil, "", err
	}
	creds, err := ParseAppCredentials(id, []byte(pemText))
	if err != nil {
		return nil, nil, "", fmt.Errorf("config: plugins.github.app_id_env (%s), plugins.github.private_key_env (%s): %w", g.AppIDEnv, g.PrivateKeyEnv, err)
	}
	app := NewApp(g.APIURL, creds, g.Repos[0], clock, nil)
	login := g.BotLogin
	if login == "" && lookupBot {
		ctx, cancel := context.WithTimeout(context.Background(), appLookupTimeout)
		defer cancel()
		if login, err = app.BotLogin(ctx); err != nil {
			return nil, nil, "", fmt.Errorf("config: plugins.github.app_id_env: %w", err)
		}
	}
	return NewClientWithTokens(g.APIURL, app, nil), app, login, nil
}
