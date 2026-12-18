package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

const (
	// DefaultPollInterval is how often the source polls when poll_interval is empty.
	DefaultPollInterval = 60 * time.Second

	// appLookupTimeout bounds the GitHub App bot login lookup.
	appLookupTimeout = 30 * time.Second
)

// PluginConfig is the plugins.github section of orc.yaml.
type PluginConfig struct {
	APIURL string `yaml:"api_url" doc:"API base URL; empty means https://api.github.com. Set it for GitHub Enterprise Server (https://ghe.example.com/api/v3)."`
	// Token is a ref of the personal access token.
	Token string `yaml:"token" doc:"ref of the personal access token; excludes app_id and private_key. One credential is required."`
	// AppID and PrivateKey are refs of the GitHub App credential (numeric
	// ID, PEM private key), instead of token.
	AppID      string `yaml:"app_id" doc:"ref of the GitHub App ID (a positive number); set it with private_key, instead of token. Needs repos."`
	PrivateKey string `yaml:"private_key" doc:"ref of the GitHub App private key (PEM, PKCS#1 or PKCS#8); set it with app_id."`
	BotLogin   string `yaml:"bot_login" doc:"the account orc writes as. Events from it are marked as a bot's, so a wait does not wake on orc's own comments and reviews; a wrong value makes orc react to itself. Set it to the token user's login; for an App it defaults to <app slug>[bot]."`
	// WebhookSecret is a ref of the webhook signature secret.
	WebhookSecret string   `yaml:"webhook_secret" doc:"ref of the webhook secret, resolved on each webhook. Without it every webhook delivery is rejected with 401; polling still works."`
	Repos         []string `yaml:"repos" doc:"the repositories the event source covers, each org/name or org/*; webhook deliveries for other repositories are ignored. Optional for a token, required for an App. A repository must be in it for delete_branches to apply."`
	// DeleteBranches are the only branches github.branch.delete may delete
	// (names or prefix/*), in the repositories of repos. Empty: the node
	// always fails. Keep default branches out.
	DeleteBranches []string `yaml:"delete_branches" doc:"the only branches github.branch.delete may delete, names or prefix/* (never a bare *), in the repositories of repos. Empty: the node always fails. Keep default branches out."`
	// PollInterval is a Go duration (default DefaultPollInterval).
	PollInterval string `yaml:"poll_interval" doc:"Go duration between polls of the event source; default 60s."`
	// Trusted decides whose comments and reviews reach workflows.
	Trusted TrustedConfig `yaml:"trusted" doc:"whose comments and reviews reach workflows (see Trusted authors)."`
}

// TrustedConfig is plugins.github.trusted: listed logins, and anyone with
// at least the given repository permission (default write).
type TrustedConfig struct {
	Logins     []string `yaml:"logins" doc:"logins that are always trusted (case-insensitive, no lookup)."`
	Permission string   `yaml:"permission" doc:"the least repository permission of a trusted author: read, triage, write, maintain or admin; default write."`
}

type githubPlugin struct{}

// Plugin returns the github plugin.
func Plugin() plugin.Plugin { return githubPlugin{} }

func (githubPlugin) Name() string { return SourceName }

// Offline contributes the node types without clients.
func (githubPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{
		NodeTypes:        nodeTypes(nil, plugin.PluginDeps{}),
		EventTypes:       eventTypes(),
		HasGitHost:       true,
		HasScriptClients: true,
		ProxyNames:       []string{gitProxy, ActionsProxy},
		UI:               uiEntries(),
		Definitions:      definitions(),
	}
}

type boundaries struct {
	prs           nodes.PullRequests
	closers       nodes.Closer
	branches      nodes.Branches
	comments      nodes.Comments
	reviewReplies nodes.ReviewReplies
	files         nodes.RepoFiles
	issueLabels   nodes.IssueLabels
	runs          nodes.WorkflowRuns
	runLogs       nodes.WorkflowRunLogReader
}

func nodeTypes(b *boundaries, deps plugin.PluginDeps) map[string]core.NodeType {
	if b == nil {
		b = &boundaries{}
	}
	d := nodeDefs()
	return map[string]core.NodeType{
		"github.pr":                nodes.NewGitHubPR(d["github.pr"], b.prs, b.files, deps.Manifests, deps.ParseManifest),
		"github.comment":           nodes.NewGitHubComment(d["github.comment"], b.comments),
		"github.review_reply":      nodes.NewGitHubReviewReply(d["github.review_reply"], b.reviewReplies),
		"github.labels":            nodes.NewGitHubLabels(d["github.labels"], b.issueLabels),
		"github.branch.delete":     nodes.NewGitHubBranchDelete(d["github.branch.delete"], b.branches),
		"github.close":             nodes.NewGitHubClose(d["github.close"], b.closers),
		"github.workflow_dispatch": nodes.NewGitHubWorkflowDispatch(d["github.workflow_dispatch"], b.runs),
		"github.workflow_run_logs": nodes.NewGitHubWorkflowRunLogs(d["github.workflow_run_logs"], b.runLogs),
		"github.merge":             nodes.NewGitHubMerge(d["github.merge"], b.prs, b.files, deps.Manifests, deps.ParseManifest),
	}
}

// checkConfig decodes the config and checks the keys that need no
// environment.
func checkCredential(g *PluginConfig) error {
	hasApp := g.AppID != "" || g.PrivateKey != ""
	switch {
	case hasApp && g.Token != "":
		return fmt.Errorf("config: plugins.github.token and plugins.github.app_id/plugins.github.private_key are mutually exclusive")
	case (g.AppID == "") != (g.PrivateKey == "") && g.Token == "":
		return fmt.Errorf("config: plugins.github.app_id and plugins.github.private_key must be set together")
	case !hasApp && g.Token == "":
		return fmt.Errorf("config: plugins.github needs a credential: token, or app_id and private_key")
	case hasApp && len(g.Repos) == 0:
		return fmt.Errorf("config: plugins.github.app_id needs plugins.github.repos (the installation is looked up through the first one: its repository, or its organization for org/*)")
	}
	return nil
}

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
	if err := checkCredential(&g); err != nil {
		return g, 0, err
	}
	return g, poll, nil
}

// Check decodes and statically checks the config.
func (githubPlugin) Check(dec plugin.Decoder, refs *secret.Checker) error {
	g, _, err := checkConfig(dec)
	if err != nil {
		return err
	}
	for _, r := range []struct{ key, ref string }{{"token", g.Token}, {"app_id", g.AppID}, {"private_key", g.PrivateKey}, {"webhook_secret", g.WebhookSecret}} {
		if r.ref == "" {
			continue
		}
		if err := refs.Check(r.ref); err != nil {
			return fmt.Errorf("config: plugins.github.%s: %w", r.key, err)
		}
	}
	return nil
}

// GitFiles builds only the repository file reader: it needs the
// credential, not the webhook secret.
func (githubPlugin) GitFiles(deps plugin.PluginDeps, dec plugin.Decoder) (nodes.RepoFiles, error) {
	g, _, err := checkConfig(dec)
	if err != nil {
		return nil, err
	}
	c, _, _, err := newClient(&g, resolverOf(deps), deps.Clock)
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
	res := resolverOf(deps)
	c, tokens, botLogin, err := newClient(&g, res, deps.Clock)
	if err != nil {
		return plugin.Contribution{}, err
	}
	var webhookSecret func(context.Context) (string, error)
	if g.WebhookSecret != "" {
		webhookSecret = func(ctx context.Context) (string, error) { return res.Resolve(ctx, g.WebhookSecret) }
	}
	gcfg := Config{APIURL: g.APIURL, BotLookup: botLogin, WebhookSecretFunc: webhookSecret, Repos: g.Repos,
		Trusted: Trusted{Logins: g.Trusted.Logins, Permission: g.Trusted.Permission}}
	files := NewRepoFiles(c)
	b := &boundaries{prs: NewPullRequests(c), closers: NewClosers(c), branches: NewBranches(c, deleteRule(g.Repos, g.DeleteBranches)),
		comments: NewComments(c), reviewReplies: NewReviewReplies(c), files: files, issueLabels: NewIssueLabels(c), runs: NewWorkflowRuns(c, g.Repos, g.APIURL), runLogs: NewWorkflowRunLogReader(c, g.Repos)}
	labels := NewLabels(c, g.Repos)
	proxies, err := newProxies(g.Repos, tokens, g.APIURL)
	if err != nil {
		return plugin.Contribution{}, err
	}
	clients, err := newScriptClients(tokens, g.APIURL)
	if err != nil {
		return plugin.Contribution{}, err
	}
	return plugin.Contribution{
		Source:                NewSource(c, gcfg, deps.Clock),
		Differ:                NewLookupDiffer(botLogin),
		PollInterval:          poll,
		NodeTypes:             nodeTypes(b, deps),
		EventTypes:            eventTypes(),
		Linkers:               []core.SubjectLinker{SubjectLinks{}},
		Describers:            []core.EventDescriber{EventDescriptions{}},
		ScriptFunctions:       map[string]cp.ScriptFunc{"github.token": tokenFunc(tokens)},
		ScriptPluginFunctions: []string{"github.token"},
		Proxies:               proxies,
		ScriptClients:         clients,
		HookSecret:            g.WebhookSecret,
		GitHost:               &plugin.GitHost{Repos: g.Repos, Files: files},
		UI:                    uiEntries(),
		OnWorkflows:           func(ctx context.Context, defs []core.Workflow) { ensureLabels(ctx, labels, defs, deps.Logger) },
	}, nil
}

// tokenFunc is the script function github.token(): the App installation
// token or the personal access token, refreshed with the request's ctx.
// An optional object {repositories, permissions} narrows an App token; a
// personal access token cannot be narrowed.
func tokenFunc(tokens TokenSource) cp.ScriptFunc {
	return func(ctx context.Context, args []any) (any, error) {
		scope, err := parseTokenScope(args)
		if err != nil {
			return nil, err
		}
		if scope.IsZero() {
			return tokens.Token(ctx)
		}
		scoped, ok := tokens.(ScopedTokenSource)
		if !ok {
			return nil, errors.New("github.token: a personal access token cannot be narrowed to repositories or permissions; configure a GitHub App")
		}
		return scoped.ScopedToken(ctx, scope)
	}
}

// parseTokenScope reads the argument of github.token(): none, or one object
// with the optional keys repositories (a list of names) and permissions (a
// map of permission to access).
func parseTokenScope(args []any) (TokenScope, error) {
	var scope TokenScope
	switch len(args) {
	case 0:
		return scope, nil
	case 1:
	default:
		return scope, fmt.Errorf("github.token: takes at most one argument, got %d", len(args))
	}
	if args[0] == nil {
		return scope, nil
	}
	obj, ok := args[0].(map[string]any)
	if !ok {
		return scope, fmt.Errorf("github.token: the argument must be an object {repositories, permissions}, got %T", args[0])
	}
	for k, v := range obj {
		switch k {
		case "repositories":
			list, ok := v.([]any)
			if !ok {
				return scope, errors.New("github.token: repositories must be a list of repository names")
			}
			for _, e := range list {
				name, ok := e.(string)
				if !ok || name == "" {
					return scope, errors.New("github.token: repositories must be a list of non-empty repository names")
				}
				if strings.Contains(name, "/") {
					return scope, fmt.Errorf("github.token: repository %q must be a bare name without the owner", name)
				}
				scope.Repositories = append(scope.Repositories, name)
			}
		case "permissions":
			m, ok := v.(map[string]any)
			if !ok {
				return scope, errors.New("github.token: permissions must be an object of permission to access")
			}
			scope.Permissions = map[string]string{}
			for name, lv := range m {
				level, ok := lv.(string)
				if !ok || level == "" {
					return scope, fmt.Errorf("github.token: permission %q must be a string such as \"read\" or \"write\"", name)
				}
				scope.Permissions[name] = level
			}
		default:
			return scope, fmt.Errorf("github.token: unknown key %q (allowed: repositories, permissions)", k)
		}
	}
	return scope, nil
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

// resolverOf returns the shared resolver, or one with only env: for a
// plugin built without the control plane.
func resolverOf(deps plugin.PluginDeps) *secret.Resolver {
	if deps.Secrets != nil {
		return deps.Secrets
	}
	return secret.NewResolver(deps.Clock)
}

// botLookup finds the bot login of a GitHub App on first use, memoized; a
// failure is retried on the next use.
type botLookup struct {
	app *App

	mu    sync.Mutex
	login string
}

func (b *botLookup) get(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.login != "" {
		return b.login, nil
	}
	ctx, cancel := context.WithTimeout(ctx, appLookupTimeout)
	defer cancel()
	login, err := b.app.BotLogin(ctx)
	if err != nil {
		return "", err
	}
	b.login = login
	return login, nil
}

// newClient returns the REST client of the config (token: a personal access
// token; app_id and private_key: a GitHub App installation), its token
// source and the lookup of the bot login (bot_login, or <app slug>[bot] for
// an App without one). It reads no secret: the refs resolve at each use.
func newClient(g *PluginConfig, res *secret.Resolver, clock core.Clock) (*Client, TokenSource, func(context.Context) (string, error), error) {
	if err := checkCredential(g); err != nil {
		return nil, nil, nil, err
	}
	static := func(context.Context) (string, error) { return g.BotLogin, nil }
	if g.Token != "" {
		src := RefToken{Resolve: res.Resolve, Ref: g.Token}
		return NewClientWithTokens(g.APIURL, src, nil), src, static, nil
	}
	creds := func(ctx context.Context) (AppCredentials, error) {
		id, err := res.Resolve(ctx, g.AppID)
		if err != nil {
			return AppCredentials{}, fmt.Errorf("plugins.github.app_id: %w", err)
		}
		pemText, err := res.Resolve(ctx, g.PrivateKey)
		if err != nil {
			return AppCredentials{}, fmt.Errorf("plugins.github.private_key: %w", err)
		}
		c, err := ParseAppCredentials(id, []byte(pemText))
		if err != nil {
			return AppCredentials{}, fmt.Errorf("plugins.github.app_id, plugins.github.private_key: %w", err)
		}
		return c, nil
	}
	app := NewLazyApp(g.APIURL, creds, g.Repos[0], clock, nil)
	lookup := static
	if g.BotLogin == "" {
		lookup = (&botLookup{app: app}).get
	}
	return NewClientWithTokens(g.APIURL, app, nil), app, lookup, nil
}
