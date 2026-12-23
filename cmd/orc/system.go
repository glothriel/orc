package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"

	"orc/internal/manifests"

	"orc/internal/agent/acp"
	"orc/internal/agent/result"
	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/dsl"
	durabledbos "orc/internal/durable/dbos"
	"orc/internal/engine"
	"orc/internal/events"
	"orc/internal/expr"
	"orc/internal/scriptplugin"
	"orc/internal/secret"
	"orc/internal/store/sqlite"
	"orc/internal/sys"
	"orc/internal/transport/inproc"
	"orc/internal/worker"
	"orc/internal/worker/handlers"
	"orc/internal/worker/skills"
	"orc/internal/worker/workspace"
)

// system is a running orc process: a control plane (db, host), workers,
// or both (orc dev).
type system struct {
	db   *sqlite.DB
	host *durabledbos.Host
	// hub carries live projection changes to SSE; registry lists workers.
	hub        *cp.Hub
	registry   *cp.Registry
	chats      *cp.ChatService
	types      *core.Registry[core.NodeType]
	linkers    []core.SubjectLinker
	describers []core.EventDescriber
	ui         []core.UIEntry
	eval       core.Evaluator
	clock      core.Clock
	events     *eventsRuntime
	secrets    *secret.Resolver
	cpCfg      cpConfig
	logger     *slog.Logger
	runCtx     context.Context //nolint:containedctx // lifetime of the background goroutines
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	// stopper terminates and interrupts workflow runs (engine on host).
	stopper cp.WorkflowRunStopper
}

func newEmptySystem(ctx context.Context) *system {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	return &system{runCtx: runCtx, cancel: cancel}
}

// background runs fn until close.
func (s *system) background(fn func(ctx context.Context) error) {
	s.wg.Add(1)
	go func() { defer s.wg.Done(); _ = fn(s.runCtx) }()
}

// newSystem wires orc dev: the CP and one worker connected through the
// in-process transport.
func newSystem(ctx context.Context, cpCfg cpConfig, workerCfg workerConfig, logger *slog.Logger) (*system, error) {
	hub := inproc.NewHub()
	s, err := newControlPlane(ctx, cpCfg, hub, logger)
	if err != nil {
		return nil, err
	}
	if err := s.addWorker(ctx, workerCfg, hub.Client(), hub.Egress(workerCfg.ID), logger); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// newControlPlane wires the CP (worker registry, dispatcher, engine on DBOS
// and SQLite) serving workers on server. Call host.Launch afterwards.
// cpTransport is the CP side of a CP-worker transport.
type cpTransport interface {
	core.WorkerServer
	core.EgressServer
	core.PluginBundleServer
}

func newControlPlane(ctx context.Context, cpCfg cpConfig, server cpTransport, logger *slog.Logger) (*system, error) {
	if err := os.MkdirAll(cpCfg.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("data dir: %w", err)
	}
	orcDB, dbosURL := devPaths(cpCfg.DataDir)
	db, err := sqlite.Open(ctx, orcDB)
	if err != nil {
		return nil, err
	}
	s := newEmptySystem(ctx)
	s.db, s.cpCfg, s.logger = db, cpCfg, logger
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	clock := sys.NewClock()
	eval := expr.New(0)

	var host *durabledbos.Host
	results := messageSenderFunc(func(ctx context.Context, id, topic string, msg any) error { return host.Send(ctx, id, topic, msg) })
	// projection stores publish their changes for the UI (SSE)
	hub := cp.NewHub()
	pub := cp.NewPublishing(hub, logger)
	registry := cp.NewRegistry(cp.RegistryDeps{Jobs: db.Jobs(), WorkflowRuns: db.WorkflowRuns(), Events: pub.JobEvents(db.JobEvents()), Results: results, Server: server, Clock: clock, Logger: logger})
	central := manifests.NewDir(cpCfg.ManifestsDir)
	workflowRuns := pub.WorkflowRuns(cp.NewReleasingWorkflowRuns(db.WorkflowRuns(), cp.ReleaseDeps{Affinity: db.Affinity(), Reader: db.WorkflowRuns(), Server: server, Clock: clock, Logger: logger}), db.WorkflowRuns())
	s.hub, s.registry, s.clock, s.eval = hub, registry, clock, eval

	ints, err := newIntegrations(cpCfg, clock, central)
	if err != nil {
		return nil, err
	}
	s.secrets = ints.secrets
	upstreams, err := proxyEntries(cpCfg, ints)
	if err != nil {
		return nil, err
	}
	registry.SetProxies(sortedKeys(upstreams))
	skills, err := newSkillCatalog(cpCfg.skills, cpCfg.Skills, ints.built)
	if err != nil {
		return nil, err
	}
	dispatcher := cp.NewDispatcher(cp.DispatcherDeps{Manifests: central, Registry: registry, Jobs: db.Jobs(), Affinity: db.Affinity(), Server: server, Clock: clock, Logger: logger, HandWritten: sortedKeys(cpCfg.Proxies), CheckAccess: accessChecker(cpCfg), Skills: skills})
	server.HandleEgress(cp.NewEgress(upstreams, nil, logger).WithTools(db.Jobs(), registry, declaredToolProxies(ints.built)))
	server.HandlePluginBundles(scriptplugin.Bundles(cpCfg.script, logger))
	maps := pub.Maps(db.Maps())
	nd := deps{maps: maps, defs: db.Workflows(), contract: newContract(), title: uiTitle(cpCfg, slog.New(slog.DiscardHandler)), plugins: ints.pluginTypes}
	types, err := newNodeTypes(nd)
	if err != nil {
		return nil, err
	}
	s.types, s.linkers, s.ui = types, ints.linkers, pluginUI(ints.built)
	s.describers = ints.describers
	hint := unknownTypeHint(newPluginRegistry(cpCfg.script), cpCfg.Plugins)
	defs, err := loadWorkflows(ctx, cpCfg.WorkflowsDir, types, hint, builtEventTypes(ints.built), accessChecks(cpCfg, nil), eval, db.Workflows())
	if err != nil {
		return nil, err
	}
	ints.onWorkflows(ctx, defs)
	// the reconcile is built after the engine (its router needs the host)
	publisher := eventPublisherFunc(func(ctx context.Context, ev core.Event) error { return s.events.reconcile.Publish(ctx, ev) })
	eng := engine.New(engine.Deps{Publisher: publisher, Types: types, UnknownTypeHint: hint, Defs: db.Workflows(), WorkflowRuns: workflowRuns, Reader: db.WorkflowRuns(), NodeRuns: pub.NodeRuns(db.NodeRuns()), Maps: maps,
		Eval: eval, Jobs: dispatcher, Events: events.NewWaiter(db.Subscriptions(), db.Inbox(), results, pub.NodeRuns(db.NodeRuns()), clock), Clock: clock, Logger: logger})
	poll, err := cpCfg.dbosPollInterval()
	if err != nil {
		return nil, err
	}
	host, err = durabledbos.New(ctx, durabledbos.Config{DatabaseURL: dbosURL, Logger: logger, PollInterval: poll}, eng.RunWorkflowRun)
	if err != nil {
		return nil, err
	}
	s.host = host
	eng.Bind(host)
	s.stopper = stopper{eng: eng, host: host}
	s.events = newEventsRuntime(db, host, eventInterrupter{eng: eng, host: host}, ints, defs, eval, clock, logger)
	s.chats = cp.NewChatService(cp.ChatDeps{Chats: db.Chats(), WorkflowRuns: db.WorkflowRuns(), NodeRuns: db.NodeRuns(), Jobs: db.Jobs(), Registry: registry,
		Server: server, Events: s.events, Broadcaster: hub, Clock: clock, IDs: sys.NewIDGen(), Logger: logger})
	registry.SetChats(s.chats)
	if err := s.chats.FailRunning(ctx, "", "the control plane restarted during the answer; send the message again"); err != nil {
		return nil, err
	}
	s.background(func(ctx context.Context) error { return server.Serve(ctx, registry) })
	ok = true
	return s, nil
}

// newWorkerProcess wires a standalone worker (orc worker).
func newWorkerProcess(ctx context.Context, workerCfg workerConfig, client core.CPClient, egress core.EgressTunnel, logger *slog.Logger) (*system, error) {
	s := newEmptySystem(ctx)
	if err := s.addWorker(ctx, workerCfg, client, egress, logger); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// addWorker wires a worker (workspaces, job handlers, result collector,
// sandboxes) that talks to the CP through client, its sandboxes reaching
// the CP's egress through egress, and runs it in the background.
func (s *system) addWorker(ctx context.Context, workerCfg workerConfig, client core.CPClient, egress core.EgressTunnel, logger *slog.Logger) error {
	collector := result.NewCollector(logger)
	driver, err := sandboxDriver(ctx, workerCfg, logger)
	if err != nil {
		return err
	}
	// the sandboxes of an earlier process of this worker: the driver destroys
	// or keeps them
	recovered, err := driver.Recover(ctx)
	if err != nil {
		return fmt.Errorf("sandbox recover: %w", err)
	}
	if len(recovered) > 0 {
		logger.Info("recovered sandboxes of an earlier worker process", "sandboxes", recovered)
	}
	if workerCfg.MaxJobs != 0 {
		logger.Warn("max_jobs is ignored; set concurrency_pools instead", "max_jobs", workerCfg.MaxJobs)
	}
	pools := worker.PoolSizes(workerCfg.ConcurrencyPools)
	maxRunning := workerCfg.Sandbox.MaxRunning
	if maxRunning <= 0 {
		maxRunning = pools[core.PoolHeavy]
	}
	sleepAfter := workerCfg.Sandbox.SleepAfter
	if sleepAfter <= 0 {
		sleepAfter = worker.DefaultSleepAfter
	}
	logger.Info("sandbox pool", "concurrency_pools", pools, "max_running", maxRunning, "sleep_after", sleepAfter)
	clock := sys.NewClock()
	proxies, gitProxy, err := workerProxies(workerCfg, logger)
	if err != nil {
		return err
	}
	sandboxPl, err := workerSandboxPlugins(workerCfg.Plugins)
	if err != nil {
		return err
	}
	pluginSetups := sandboxPl.setups
	scripts := scriptplugin.NewWorkerSet(egress, workerCfg.Plugins, isBundled, logger)
	gateways := gatewayDriver(driver, egress, proxies, workerCfg.Sandbox, logger)
	gateways.Local = map[string]core.LocalGateway{core.ToolServer: collector}
	if workerCfg.Sandbox.Driver == "firecracker" {
		scripts.CheckAgainst(fixedProxies(nil, proxies))
		gateways.Dynamic = func() []worker.Proxy { return scriptProxies(scripts) }
	}
	sandboxes := worker.NewWorkflowRunSandboxes(gateways,
		worker.PoolConfig{Images: workerCfg.Sandbox.imageNames(), WorkerID: workerCfg.ID, MaxRunning: maxRunning, SleepAfter: sleepAfter, Clock: clock, Logger: logger,
			PluginSetups: pluginSetups, PluginSetupTimeout: workerCfg.Sandbox.PluginSetupTimeout,
			DynamicPluginSetups: func() []worker.PluginSetup { return scriptPluginSetups(scripts) }})
	ws := workspace.New(sandboxes, workerCfg.GitURL, gitProxy, workspace.Identity{Name: workerCfg.GitIdentity.Name, Email: workerCfg.GitIdentity.Email}, dsl.ParseManifest)
	cpProxies, err := workerCPProxies(workerCfg)
	if err != nil {
		return err
	}
	feedback := &feedbackForwarder{}
	tools, _, err := workerPlugins(workerCfg.Plugins, egress)
	if err != nil {
		return err
	}
	jobHandlers, agents, err := newJobHandlers(ws, sandboxes, collector, feedback, tools, scripts, gitProxy, workerCfg, logger)
	if err != nil {
		return err
	}
	e := worker.New(worker.Config{Tools: bundledToolProxies(tools), ID: workerCfg.ID, Version: version, Repos: workerCfg.Repos, Agents: agents, Root: workerCfg.Root, ConcurrencyPools: workerCfg.ConcurrencyPools, Sandboxes: recovered, Proxies: cpProxies, Images: workerCfg.Sandbox.imageNames()},
		worker.Deps{Client: client, Plugins: scripts, Handlers: jobHandlers, Workspaces: ws, Sandboxes: sandboxes, Orphans: sandboxes, Clock: clock, Logger: logger})
	feedback.worker = e
	s.background(e.Run)
	return nil
}

// feedbackForwarder hands chat feedback to the worker, which is created
// after its job handlers.
type feedbackForwarder struct{ worker *worker.Worker }

func (f *feedbackForwarder) SendFeedback(ctx context.Context, jobID, text string) (string, error) {
	return f.worker.SendFeedback(ctx, jobID, text)
}

func (s *system) close() {
	s.cancel()
	s.wg.Wait()
	if s.host != nil {
		_ = s.host.Close(context.Background())
	}
	if s.db != nil {
		_ = s.db.Close()
	}
}

// loadWorkflows validates the workflows directory and stores every
// workflow.
func loadWorkflows(ctx context.Context, dir string, types core.Lookup[core.NodeType], hint func(string) string, eventTypes []string, checks dsl.Checks, eval *expr.Evaluator, store core.WorkflowStore) ([]core.Workflow, error) {
	defs, probs, err := dsl.NewLoader(types, eval).WithUnknownTypeHint(hint).WithEventTypes(eventTypes).WithChecks(checks).LoadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("workflows: %w", err)
	}
	if len(probs) > 0 {
		msg := ""
		for _, p := range probs {
			msg += "\n" + p.String()
		}
		return nil, fmt.Errorf("%w: workflows in %s:%s", errValidation, dir, msg)
	}
	for _, d := range defs {
		if err := store.Put(ctx, d); err != nil {
			return nil, fmt.Errorf("store workflow %s: %w", d.Name, err)
		}
	}
	return defs, nil
}

// newJobHandlers registers one handler per job kind; it returns the names
// of the agents.
func newJobHandlers(ws *workspace.Git, sandboxes core.WorkflowRunSandboxes, collector *result.Collector, feedback handlers.FeedbackSender, tools map[string]core.Tool, scripts *scriptplugin.WorkerSet, gitProxy string, cfg workerConfig, logger *slog.Logger) (*core.Registry[core.JobHandler], []string, error) {
	agentCfgs := map[string]acp.AgentConfig{}
	for name, r := range cfg.Agents {
		agentCfgs[name] = acp.AgentConfig{Command: r.Command, Args: r.Args, Env: r.Env}
	}
	agentEgress := map[string]map[string]map[string]any{}
	for name, r := range cfg.Agents {
		agentEgress[name] = r.Sandbox.Access
	}
	base := handlers.Base{GitProxy: gitProxy, DefaultAgent: cfg.defaultAgent}
	agent := acp.NewAgent(agentCfgs, logger)
	agentHandler := handlers.NewAgent(agent, sandboxes, collector, toolLookup(tools, scripts), result.Reminder, base, agentEgress, handlers.SkillSet{Names: cfg.Skills, Loader: skills.Loader{Pool: cfg.skills, Names: cfg.Skills}, Layout: acp.SkillLayoutOf})
	reg := core.NewRegistry[core.JobHandler]()
	for _, h := range []struct {
		kind string
		h    core.JobHandler
	}{
		{"shell", handlers.NewShell(sandboxes, base)},
		{"git.sync-base", handlers.NewSyncBase(sandboxes, base)},
		{"git.rebase", handlers.NewRebase(sandboxes, base)},
		{"git.push", handlers.NewPush(sandboxes, base)},
		{"git.tag", handlers.NewTag(sandboxes, base)},
		{"workspace.release", handlers.NewRelease(ws, sandboxes)},
		{"agent", agentHandler},
		{cp.ChatJobKind, handlers.NewChat(agent, sandboxes, collector, ws, feedback, base, agentEgress)},
	} {
		if err := reg.Register(h.kind, h.h); err != nil {
			return nil, nil, err
		}
	}
	agents := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		agents = append(agents, name)
	}
	sort.Strings(agents)
	return reg, agents, nil
}

// stopper is the cp.WorkflowRunStopper: the engine on the workflow host.
type stopper struct {
	eng  *engine.Engine
	host core.WorkflowControl
}

func (s stopper) Terminate(ctx context.Context, id string) error {
	return s.eng.Terminate(ctx, s.host, id)
}

func (s stopper) Interrupt(ctx context.Context, id string) error {
	return s.eng.Interrupt(ctx, s.host, id, nil)
}

// eventInterrupter is the events.Interrupter: the engine on the workflow host,
// with the event as the cause.
type eventInterrupter struct {
	eng  *engine.Engine
	host core.WorkflowControl
}

func (i eventInterrupter) Interrupt(ctx context.Context, id string, cause core.InterruptCause) error {
	return i.eng.Interrupt(ctx, i.host, id, &cause)
}

type messageSenderFunc func(ctx context.Context, id, topic string, msg any) error

func (f messageSenderFunc) Send(ctx context.Context, id, topic string, msg any) error {
	return f(ctx, id, topic, msg)
}

// eventPublisherFunc adapts a function to core.EventPublisher.
type eventPublisherFunc func(ctx context.Context, ev core.Event) error

func (f eventPublisherFunc) Publish(ctx context.Context, ev core.Event) error { return f(ctx, ev) }
