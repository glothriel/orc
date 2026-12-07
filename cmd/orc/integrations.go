package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/dsl"
	"orc/internal/events"
	"orc/internal/integrations/github"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/slack"
	"orc/internal/nodes"
	"orc/internal/store/sqlite"
	"orc/internal/sys"
)

// integrations are the configured GitHub and Jira integrations: node
// boundaries, event sources, differs and poll intervals. An absent config
// section leaves its fields nil and nothing of it is registered.
type integrations struct {
	github *githubDeps
	jira   *jiraDeps
	slack  *slackDeps
	// githubToken is the token of the github section (a personal access
	// token or an App installation token), for git over the egress.
	githubToken cp.Credential
	sources     *core.Registry[core.Source]
	differs     *core.Registry[core.Differ]
	polls       map[string]time.Duration
	// linkers give the subject links of the configured integrations.
	linkers []core.SubjectLinker
}

type githubDeps struct {
	prs      nodes.PullRequests
	closers  nodes.Closer
	branches nodes.Branches
	comments nodes.Comments
	files    nodes.RepoFiles
	labels   *github.Labels
	// issueLabels backs github.labels.
	issueLabels nodes.IssueLabels
}

type jiraDeps struct {
	comments nodes.Comments
}

type slackDeps struct {
	replies nodes.Comments
	threads nodes.Comments
}

// env reads a required environment variable named by a config key.
func env(section, key, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("config: %s.%s is required", section, key)
	}
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("config: %s.%s: environment variable %s is not set", section, key, name)
	}
	return v, nil
}

// optionalEnv reads an environment variable named by an optional key.
func optionalEnv(section, key, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	return env(section, key, name)
}

func newIntegrations(cfg cpConfig, clock core.Clock) (*integrations, error) {
	ints := &integrations{sources: core.NewRegistry[core.Source](), differs: core.NewRegistry[core.Differ](), polls: map[string]time.Duration{}}
	if g := cfg.GitHub; g != nil {
		c, tokens, botLogin, err := githubClient(g, clock)
		if err != nil {
			return nil, err
		}
		ints.githubToken = tokens.Token
		secret, err := optionalEnv("github", "webhook_secret_env", g.WebhookSecretEnv)
		if err != nil {
			return nil, err
		}
		poll, err := pollInterval("github", g.PollInterval, events.GitHubPollInterval)
		if err != nil {
			return nil, err
		}
		gcfg := github.Config{APIURL: g.APIURL, BotLogin: botLogin, WebhookSecret: secret, Repos: g.Repos,
			Trusted: github.Trusted{Logins: g.Trusted.Logins, Permission: g.Trusted.Permission}}
		ints.linkers = append(ints.linkers, github.SubjectLinks{})
		ints.github = &githubDeps{prs: github.NewPullRequests(c), closers: github.NewClosers(c), branches: github.NewBranches(c, pushGuard(cfg)), comments: github.NewComments(c), files: github.NewRepoFiles(c), labels: github.NewLabels(c, g.Repos), issueLabels: github.NewIssueLabels(c)}
		if err := ints.add(github.SourceName, github.NewSource(c, gcfg, clock), github.NewDiffer(botLogin), poll); err != nil {
			return nil, err
		}
	}
	if j := cfg.Jira; j != nil {
		if j.BaseURL == "" {
			return nil, fmt.Errorf("config: jira.base_url is required")
		}
		email, err := env("jira", "email_env", j.EmailEnv)
		if err != nil {
			return nil, err
		}
		token, err := env("jira", "token_env", j.TokenEnv)
		if err != nil {
			return nil, err
		}
		hook, err := optionalEnv("jira", "webhook_token_env", j.WebhookTokenEnv)
		if err != nil {
			return nil, err
		}
		poll, err := pollInterval("jira", j.PollInterval, events.JiraPollInterval)
		if err != nil {
			return nil, err
		}
		c := jira.NewClient(j.BaseURL, email, token, nil)
		jcfg := jira.Config{BaseURL: j.BaseURL, Email: email, Token: token, BotAccountID: j.BotAccountID, WebhookToken: hook, JQL: j.JQL}
		ints.linkers = append(ints.linkers, jira.NewSubjectLinks(j.BaseURL))
		ints.jira = &jiraDeps{comments: jira.NewComments(c)}
		if err := ints.add(jira.SourceName, jira.NewSource(c, jcfg, clock), jira.NewDiffer(j.BotAccountID), poll); err != nil {
			return nil, err
		}
	}
	if s := cfg.Slack; s != nil {
		token, err := env("slack", "bot_token_env", s.BotTokenEnv)
		if err != nil {
			return nil, err
		}
		secret, err := env("slack", "signing_secret_env", s.SigningSecretEnv)
		if err != nil {
			return nil, err
		}
		scfg := slack.Config{APIURL: s.APIURL, BotToken: token, SigningSecret: secret, Channels: s.Channels, Users: s.Users}
		c := slack.NewClient(s.APIURL, token, nil)
		ints.linkers = append(ints.linkers, slack.NewSubjectLinks())
		ints.slack = &slackDeps{replies: slack.NewReplies(c), threads: slack.NewThreads(c)}
		// no poll interval: the Slack source is driven by webhooks only
		if err := ints.add(slack.SourceName, slack.NewSource(c, scfg, clock), slack.NewDiffer(scfg), 0); err != nil {
			return nil, err
		}
	}
	return ints, nil
}

// appLookupTimeout bounds the GitHub App bot login lookup at start.
const appLookupTimeout = 30 * time.Second

// githubClient returns the REST client of the github section (token_env:
// a personal access token; app_id_env and private_key_env: a GitHub App
// installation), its token source and the bot login (bot_login, or
// <app slug>[bot] for an App without one).
func githubClient(g *githubConfig, clock core.Clock) (*github.Client, github.TokenSource, string, error) {
	hasApp := g.AppIDEnv != "" || g.PrivateKeyEnv != ""
	switch {
	case hasApp && g.TokenEnv != "":
		return nil, nil, "", fmt.Errorf("config: github.token_env and github.app_id_env/github.private_key_env are mutually exclusive")
	case (g.AppIDEnv == "") != (g.PrivateKeyEnv == "") && g.TokenEnv == "":
		return nil, nil, "", fmt.Errorf("config: github.app_id_env and github.private_key_env must be set together")
	case !hasApp && g.TokenEnv == "":
		return nil, nil, "", fmt.Errorf("config: github needs a credential: github.token_env, or github.app_id_env and github.private_key_env")
	case !hasApp:
		token, err := env("github", "token_env", g.TokenEnv)
		if err != nil {
			return nil, nil, "", err
		}
		return github.NewClient(g.APIURL, token, nil), github.StaticToken(token), g.BotLogin, nil
	case len(g.Repos) == 0:
		return nil, nil, "", fmt.Errorf("config: github.app_id_env needs github.repos (the installation is looked up through the first one: its repository, or its organization for org/*)")
	}
	id, err := env("github", "app_id_env", g.AppIDEnv)
	if err != nil {
		return nil, nil, "", err
	}
	pemText, err := env("github", "private_key_env", g.PrivateKeyEnv)
	if err != nil {
		return nil, nil, "", err
	}
	creds, err := github.ParseAppCredentials(id, []byte(pemText))
	if err != nil {
		return nil, nil, "", fmt.Errorf("config: github.app_id_env (%s), github.private_key_env (%s): %w", g.AppIDEnv, g.PrivateKeyEnv, err)
	}
	app := github.NewApp(g.APIURL, creds, g.Repos[0], clock, nil)
	login := g.BotLogin
	if login == "" {
		ctx, cancel := context.WithTimeout(context.Background(), appLookupTimeout)
		defer cancel()
		if login, err = app.BotLogin(ctx); err != nil {
			return nil, nil, "", fmt.Errorf("config: github.app_id_env: %w", err)
		}
	}
	return github.NewClientWithTokens(g.APIURL, app, nil), app, login, nil
}

// pollInterval parses the poll_interval of a config section (def when empty).
func pollInterval(section, value string, def time.Duration) (time.Duration, error) {
	if value == "" {
		return def, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("config: %s.poll_interval: %q is not a positive duration", section, value)
	}
	return d, nil
}

func (i *integrations) add(name string, src core.Source, d core.Differ, interval time.Duration) error {
	if err := i.sources.Register(name, src); err != nil {
		return err
	}
	if err := i.differs.Register(name, d); err != nil {
		return err
	}
	i.polls[name] = interval
	return nil
}

// eventsRuntime is the event pipeline of a control plane.
type eventsRuntime struct {
	reconcile *events.Reconcile
	router    *events.EventRouter
	queue     *events.Queue
	pollers   []*events.Poller
	webhooks  *events.Webhooks
	starter   *events.WorkflowRunStarter
}

func newEventsRuntime(db *sqlite.DB, host events.Host, interrupter events.Interrupter, ints *integrations, defs []core.Workflow, eval core.Evaluator, clock core.Clock, logger *slog.Logger) *eventsRuntime {
	starter := events.NewStarter(events.StarterDeps{Defs: db.Workflows(), Validator: dsl.NewInputValidator(), Host: host, IDs: sys.NewIDGen()})
	router := events.NewRouter(events.RouterDeps{Subscriptions: db.Subscriptions(), Host: host, Triggers: events.NewTriggerIndex(defs),
		Interrupts: events.NewInterruptIndex(defs), Interrupter: interrupter,
		WorkflowRuns: db.WorkflowRuns(), Starter: starter, Eval: eval, Logger: logger})
	rec := events.NewReconcile(events.ReconcileDeps{Sources: ints.sources, Differs: ints.differs, Snapshots: db.Snapshots(),
		Inbox: db.Inbox(), Router: router, Logger: logger})
	queue := events.NewQueue(rec, events.DefaultWorkers, logger)
	rt := &eventsRuntime{reconcile: rec, router: router, queue: queue, webhooks: events.NewWebhooks(ints.sources, queue, logger), starter: starter}
	for _, name := range ints.sources.Names() {
		if ints.polls[name] <= 0 {
			continue
		}
		src, _ := ints.sources.Get(name)
		rt.pollers = append(rt.pollers, events.NewPoller(name, ints.polls[name],
			events.PollerDeps{Source: src, Cursors: db.Cursors(), Queue: queue, Clock: clock, Logger: logger}))
	}
	return rt
}

// startEvents routes events left unrouted by a crash, then runs the
// reconcile queue and the pollers in the background.
func (s *system) startEvents(ctx context.Context, logger *slog.Logger) {
	if err := s.events.reconcile.RouteUnrouted(ctx); err != nil {
		logger.Warn("routing unrouted events failed", "err", err)
	}
	s.background(s.events.queue.Run)
	for _, p := range s.events.pollers {
		s.background(p.Run)
	}
}

// apiConfig builds the API auth config: HTTP Basic needs password_env unless
// auth.proxy is set, then Basic is off without it.
func apiConfig(cfg cpConfig) (cp.APIConfig, error) {
	var password string
	var err error
	if cfg.Auth.Proxy != nil {
		password, err = optionalEnv("auth", "password_env", cfg.Auth.PasswordEnv)
	} else {
		password, err = env("auth", "password_env", cfg.Auth.PasswordEnv)
	}
	if err != nil {
		return cp.APIConfig{}, err
	}
	ac := cp.APIConfig{Username: cfg.Auth.Username, Password: password}
	if p := cfg.Auth.Proxy; p != nil {
		ac.Proxy = &cp.ProxyAuth{EmailHeader: p.EmailHeader, GroupsHeader: p.GroupsHeader, Emails: p.Emails, Groups: p.Groups}
	}
	return ac, nil
}

// httpHandler is the HTTP API and the front (HTTP Basic), the webhooks and /healthz.
func (s *system) httpHandler(cfg cpConfig, logger *slog.Logger) (http.Handler, error) {
	apiCfg, err := apiConfig(cfg)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	api := cp.NewAPI(cp.APIDeps{Starter: s.events.starter, Stopper: s.stopper, Archiver: cp.NewArchiveService(s.db.WorkflowRuns(), s.db.WorkflowRuns()), WorkflowRuns: s.db.WorkflowRuns(), Workflows: s.db.Workflows(),
		NodeRuns: s.db.NodeRuns(), Maps: s.db.Maps(), JobEvents: s.db.JobEvents(), Jobs: s.db.Jobs(), Subscriptions: s.db.Subscriptions(), SubjectLinkers: s.linkers, NodeTypes: s.types, Eval: s.eval, Edges: s.registry,
		Broadcaster: s.hub, Chats: s.chats, Clock: s.clock, Front: cp.NewFront(frontFS()), Logger: logger},
		apiCfg)
	// the API serves /api/ and the front (every other path), both behind HTTP Basic
	mux.Handle("/", api)
	mux.Handle("/hooks/", s.events.webhooks)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return mux, nil
}

// listenHTTP binds the HTTP address; the server runs in the background
// until close.
func (s *system) listenHTTP(addr string, h http.Handler) (string, error) {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return "", fmt.Errorf("http listen: %w", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	s.background(func(ctx context.Context) error {
		go func() { <-ctx.Done(); _ = srv.Shutdown(context.WithoutCancel(ctx)) }()
		if err := srv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http: %w", err)
		}
		return nil
	})
	return lis.Addr().String(), nil
}

// Accepting and Publish make the events runtime the cp.FeedbackEvents of
// the chats.
func (rt *eventsRuntime) Accepting(ctx context.Context, ev core.Event) (bool, error) {
	return rt.router.Accepting(ctx, ev)
}

func (rt *eventsRuntime) Publish(ctx context.Context, ev core.Event) error {
	return rt.reconcile.Publish(ctx, ev)
}

// githubRepoFiles returns the repository file boundary of the github
// section (validate compares central manifests with repository files).
func githubRepoFiles(g *githubConfig) (nodes.RepoFiles, error) {
	c, _, _, err := githubClient(g, sys.NewClock())
	if err != nil {
		return nil, err
	}
	return github.NewRepoFiles(c), nil
}
