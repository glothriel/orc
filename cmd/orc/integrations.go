package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/dsl"
	"orc/internal/events"
	"orc/internal/plugin"
	"orc/internal/secret"
	"orc/internal/store/sqlite"
	"orc/internal/sys"
)

// integrations are the configured plugins: node types, event sources, differs
// and poll intervals. A plugin absent from the config registers nothing.
type integrations struct {
	// built are the contributions of the configured plugins, by name.
	built map[string]plugin.Contribution
	// pluginTypes are the node types of the configured plugins.
	pluginTypes map[string]core.NodeType
	sources     *core.Registry[core.Source]
	hooks       *core.Registry[core.EventHook]
	differs     *core.Registry[core.Differ]
	polls       map[string]time.Duration
	// linkers give the subject links of the configured integrations.
	linkers []core.SubjectLinker
	// describers say in words what event filters wait for.
	describers []core.EventDescriber
	// secrets resolves secret refs through the stores the plugins contribute.
	secrets *secret.Resolver
}

func newIntegrations(cfg cpConfig, clock core.Clock, central core.CentralManifests) (*integrations, error) {
	ints := &integrations{sources: core.NewRegistry[core.Source](), hooks: core.NewRegistry[core.EventHook](), differs: core.NewRegistry[core.Differ](), polls: map[string]time.Duration{}, secrets: secret.NewResolver(clock)}
	reg := newPluginRegistry(cfg.script)
	built, err := buildPlugins(reg, cfg.Plugins, plugin.PluginDeps{Clock: clock, Logger: slog.Default(), Manifests: central,
		ParseManifest: dsl.ParseManifest, Secrets: ints.secrets, Functions: plugin.NewFunctionPool(), DataDir: cfg.DataDir})
	if err != nil {
		return nil, err
	}
	ints.built = built
	for _, name := range reg.Names() {
		c, ok := built[name]
		if !ok {
			continue
		}
		ints.linkers = append(ints.linkers, c.Linkers...)
		ints.describers = append(ints.describers, c.Describers...)
		if c.Hook != nil {
			if err := ints.hooks.Register(name, c.Hook); err != nil {
				return nil, err
			}
		}
		if c.Source != nil {
			if err := ints.add(name, c.Source, c.Differ, c.PollInterval); err != nil {
				return nil, err
			}
		}
		for _, e := range c.Extensions {
			if err := ints.addExtension(name, e); err != nil {
				return nil, err
			}
		}
	}
	ints.pluginTypes = pluginNodeTypes(built)
	return ints, nil
}

// onWorkflows calls the OnWorkflows hook of every configured plugin.
func (i *integrations) onWorkflows(ctx context.Context, defs []core.Workflow) {
	for _, name := range sortedKeys(i.built) {
		if f := i.built[name].OnWorkflows; f != nil {
			f(ctx, defs)
		}
	}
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

// addExtension registers what an extension of the plugin name contributes
// under "<name>.<key>": its source with differ and poll interval, and its hook.
func (i *integrations) addExtension(name string, e plugin.Extension) error {
	id := name + "." + e.Key
	if e.Source != nil {
		if err := i.add(id, e.Source, e.Differ, e.PollInterval); err != nil {
			return err
		}
	}
	if e.Hook != nil {
		return i.hooks.Register(id, e.Hook)
	}
	return nil
}

// hookPublisher publishes the events of event hooks through the reconcile
// step, when the router says something takes them.
type hookPublisher struct {
	*events.Reconcile
	*events.EventRouter
}

// eventsRuntime is the event pipeline of a control plane.
type eventsRuntime struct {
	reconcile *events.Reconcile
	router    *events.EventRouter
	queue     *events.Queue
	pollers   []*events.Poller
	webhooks  *events.Webhooks
	starter   *events.WorkflowRunStarter
	scheduler *events.Scheduler
	// listeners are the background listeners of the plugins, by plugin name.
	listeners map[string]func(ctx context.Context) error
}

func newEventsRuntime(db *sqlite.DB, host events.Host, interrupter events.Interrupter, ints *integrations, defs []core.Workflow, eval core.Evaluator, clock core.Clock, logger *slog.Logger) *eventsRuntime {
	starter := events.NewStarter(events.StarterDeps{Defs: db.Workflows(), Validator: dsl.NewInputValidator(), Host: host, IDs: sys.NewIDGen()})
	router := events.NewRouter(events.RouterDeps{Subscriptions: db.Subscriptions(), Host: host, Triggers: events.NewTriggerIndex(defs),
		Interrupts: events.NewInterruptIndex(defs), Interrupter: interrupter,
		WorkflowRuns: db.WorkflowRuns(), Locks: db.WorkflowRuns(), Starter: starter, Eval: eval, Clock: clock, Logger: logger})
	rec := events.NewReconcile(events.ReconcileDeps{Sources: ints.sources, Differs: ints.differs, Snapshots: db.Snapshots(),
		Inbox: db.Inbox(), Router: router, Logger: logger})
	queue := events.NewQueue(rec, events.DefaultLoops, logger)
	rt := &eventsRuntime{reconcile: rec, router: router, queue: queue, webhooks: events.NewWebhooks(ints.sources, queue, logger).WithHooks(ints.hooks, hookPublisher{rec, router}), starter: starter,
		scheduler: events.NewScheduler(events.SchedulerDeps{Workflows: defs, Starter: starter, ActiveWorkflowRuns: db.WorkflowRuns(), Clock: clock, Logger: logger})}
	rt.listeners = map[string]func(ctx context.Context) error{}
	for _, name := range sortedKeys(ints.built) {
		if listen := ints.built[name].Listen; listen != nil {
			rt.listeners[name] = func(ctx context.Context) error { return listen(ctx, queue.Enqueue) }
		}
	}
	for _, name := range ints.sources.Names() {
		if ints.polls[name] <= 0 {
			continue
		}
		src, _ := ints.sources.Get(name)
		rt.pollers = append(rt.pollers, events.NewPoller(name, ints.polls[name],
			events.PollerDeps{Source: src, Cursors: db.Cursors(), Subscriptions: db.Subscriptions(), Queue: queue, Clock: clock, Logger: logger}))
	}
	return rt
}

// startEvents routes events left unrouted by a crash, then runs the
// reconcile queue, the scheduler and the pollers in the background.
func (s *system) startEvents(ctx context.Context, logger *slog.Logger) {
	if err := s.events.reconcile.RouteUnrouted(ctx); err != nil {
		logger.Warn("routing unrouted events failed", "err", err)
	}
	s.background(s.events.queue.Run)
	s.background(s.events.scheduler.Run)
	for _, p := range s.events.pollers {
		s.background(p.Run)
	}
	for _, name := range sortedKeys(s.events.listeners) {
		listen := s.events.listeners[name]
		s.background(func(ctx context.Context) error {
			if err := listen(ctx); err != nil && ctx.Err() == nil {
				logger.Error("plugin listener stopped", "plugin", name, "err", err)
			}
			return nil
		})
	}
}

// apiConfig builds the API auth config: HTTP Basic needs auth.password unless
// auth.proxy is set, then Basic is off without it. The password ref is
// resolved when a request authenticates, never here.
func apiConfig(cfg cpConfig, secrets *secret.Resolver) (cp.APIConfig, error) {
	ac := cp.APIConfig{Username: cfg.Auth.Username}
	if ref := cfg.Auth.Password; ref != "" {
		ac.PasswordFunc = func(ctx context.Context) (string, error) { return secrets.Resolve(ctx, ref) }
	} else if cfg.Auth.Proxy == nil {
		return cp.APIConfig{}, errors.New("config: auth.password is required")
	}
	if p := cfg.Auth.Proxy; p != nil {
		ac.Proxy = &cp.ProxyAuth{EmailHeader: p.EmailHeader, GroupsHeader: p.GroupsHeader, Emails: p.Emails, Groups: p.Groups}
	}
	return ac, nil
}

// httpHandler is the HTTP API and the front (HTTP Basic), the webhooks and /healthz.
func (s *system) httpHandler(cfg cpConfig, logger *slog.Logger) (http.Handler, error) {
	apiCfg, err := apiConfig(cfg, s.secrets)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	api := cp.NewAPI(cp.APIDeps{Starter: s.events.starter, Stopper: s.stopper, Archiver: cp.NewArchiveService(s.db.WorkflowRuns(), s.db.WorkflowRuns()), WorkflowRuns: s.db.WorkflowRuns(), Workflows: s.db.Workflows(),
		NodeRuns: s.db.NodeRuns(), Maps: s.db.Maps(), JobEvents: s.db.JobEvents(), Jobs: s.db.Jobs(), Subscriptions: s.db.Subscriptions(), SubjectLinkers: s.linkers, EventDescribers: s.describers, NodeTypes: s.types, UI: s.ui, UIConfig: loadUIConfig(cfg, logger), Eval: s.eval, Workers: s.registry,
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

// pollInterval parses a poll_interval of a config section (def when empty).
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
