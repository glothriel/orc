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
	"orc/internal/edge"
	"orc/internal/edge/capabilities"
	"orc/internal/edge/handlers"
	"orc/internal/edge/workspace"
	"orc/internal/engine"
	"orc/internal/events"
	"orc/internal/expr"
	"orc/internal/store/sqlite"
	"orc/internal/sys"
	"orc/internal/transport/inproc"
)

// system is a running orc process: a control plane (db, host), edges,
// or both (orc dev).
type system struct {
	db   *sqlite.DB
	host *durabledbos.Host
	// hub carries live projection changes to SSE; registry lists edges.
	hub      *cp.Hub
	registry *cp.Registry
	chats    *cp.ChatService
	types    *core.Registry[core.NodeType]
	linkers  []core.SubjectLinker
	eval     core.Evaluator
	clock    core.Clock
	events   *eventsRuntime
	cpCfg    cpConfig
	logger   *slog.Logger
	runCtx   context.Context //nolint:containedctx // lifetime of the background goroutines
	cancel   context.CancelFunc
	wg       sync.WaitGroup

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

// newSystem wires orc dev: the CP and one edge connected through the
// in-process transport.
func newSystem(ctx context.Context, cpCfg cpConfig, edgeCfg edgeConfig, logger *slog.Logger) (*system, error) {
	hub := inproc.NewHub()
	s, err := newControlPlane(ctx, cpCfg, hub, logger)
	if err != nil {
		return nil, err
	}
	if err := s.addEdge(ctx, edgeCfg, hub.Client(), hub.Egress(edgeCfg.ID), logger); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// newControlPlane wires the CP (edge registry, dispatcher, engine on DBOS
// and SQLite) serving edges on server. Call host.Launch afterwards.
// cpTransport is the CP side of a CP-edge transport.
type cpTransport interface {
	core.EdgeServer
	core.EgressServer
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
	dispatcher := cp.NewDispatcher(cp.DispatcherDeps{Manifests: central, Registry: registry, Jobs: db.Jobs(), Affinity: db.Affinity(), Server: server, Clock: clock, Logger: logger})
	workflowRuns := pub.WorkflowRuns(cp.NewReleasingWorkflowRuns(db.WorkflowRuns(), cp.ReleaseDeps{Affinity: db.Affinity(), Server: server, Clock: clock, Logger: logger}), db.WorkflowRuns())
	s.hub, s.registry, s.clock, s.eval = hub, registry, clock, eval

	ints, err := newIntegrations(cpCfg, clock)
	if err != nil {
		return nil, err
	}
	upstreams, err := egressUpstreams(cpCfg, ints)
	if err != nil {
		return nil, err
	}
	server.HandleEgress(cp.NewEgress(upstreams, nil, logger))
	maps := pub.Maps(db.Maps())
	types, err := newNodeTypes(deps{maps: maps, defs: db.Workflows(), contract: newContract(), manifests: central, github: ints.github, jira: ints.jira, plugins: ints.pluginTypes})
	if err != nil {
		return nil, err
	}
	s.types, s.linkers = types, ints.linkers
	hint := unknownTypeHint(newPluginRegistry(), cpCfg.Plugins)
	defs, err := loadWorkflows(ctx, cpCfg.WorkflowsDir, types, hint, eval, db.Workflows())
	if err != nil {
		return nil, err
	}
	ensureLabels(ctx, ints, defs, logger)
	eng := engine.New(engine.Deps{Types: types, UnknownTypeHint: hint, Defs: db.Workflows(), WorkflowRuns: workflowRuns, Reader: db.WorkflowRuns(), NodeRuns: pub.NodeRuns(db.NodeRuns()), Maps: maps,
		Eval: eval, Jobs: dispatcher, Events: events.NewWaiter(db.Subscriptions(), db.Inbox(), results, pub.NodeRuns(db.NodeRuns())), Clock: clock, Logger: logger})
	poll, err := cpCfg.dbosPollInterval()
	if err != nil {
		return nil, err
	}
	host, err = durabledbos.New(ctx, durabledbos.Config{DatabaseURL: dbosURL, Logger: logger, PollInterval: poll}, eng.RunWorkflowRun)
	if err != nil {
		return nil, err
	}
	s.host = host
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

// newEdgeProcess wires a standalone edge (orc edge).
func newEdgeProcess(ctx context.Context, edgeCfg edgeConfig, client core.CPClient, egress core.EgressTunnel, logger *slog.Logger) (*system, error) {
	s := newEmptySystem(ctx)
	if err := s.addEdge(ctx, edgeCfg, client, egress, logger); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// addEdge wires an edge (workspaces, job handlers, result collector,
// sandboxes) that talks to the CP through client, its sandboxes reaching
// the CP's egress through egress, and runs it in the background.
func (s *system) addEdge(ctx context.Context, edgeCfg edgeConfig, client core.CPClient, egress core.EgressTunnel, logger *slog.Logger) error {
	collector := result.NewCollector(logger)
	driver, err := sandboxDriver(ctx, edgeCfg, logger)
	if err != nil {
		return err
	}
	// the sandboxes of an earlier process of this edge: the driver destroys
	// or keeps them
	recovered, err := driver.Recover(ctx)
	if err != nil {
		return fmt.Errorf("sandbox recover: %w", err)
	}
	if len(recovered) > 0 {
		logger.Info("recovered sandboxes of an earlier edge process", "sandboxes", recovered)
	}
	maxJobs := edgeCfg.MaxJobs
	if maxJobs <= 0 {
		maxJobs = edge.DefaultMaxJobs
	}
	maxRunning := edgeCfg.Sandbox.MaxRunning
	if maxRunning <= 0 {
		maxRunning = maxJobs
	}
	sleepAfter := edgeCfg.Sandbox.SleepAfter
	if sleepAfter <= 0 {
		sleepAfter = edge.DefaultSleepAfter
	}
	logger.Info("sandbox pool", "max_jobs", maxJobs, "max_running", maxRunning, "sleep_after", sleepAfter)
	clock := sys.NewClock()
	sandboxes := edge.NewWorkflowRunSandboxes(edge.ServiceDriver{Driver: driver, Tunnel: egress, Egress: edgeCfg.Sandbox.Services,
		Local: map[string]core.SandboxService{core.ToolServer: collector}, Logger: logger},
		edge.PoolConfig{MaxRunning: maxRunning, SleepAfter: sleepAfter, Clock: clock, Logger: logger})
	ws := workspace.New(sandboxes, edgeCfg.GitURL, workspace.Identity{Name: edgeCfg.GitIdentity.Name, Email: edgeCfg.GitIdentity.Email}, dsl.ParseManifest)
	feedback := &feedbackForwarder{}
	jobHandlers, agents, err := newJobHandlers(ws, sandboxes, collector, feedback, egress, edgeCfg, logger)
	if err != nil {
		return err
	}
	e := edge.New(edge.Config{ID: edgeCfg.ID, Version: version, Repos: edgeCfg.Repos, Agents: agents, Root: edgeCfg.Root, MaxJobs: edgeCfg.MaxJobs, Sandboxes: recovered},
		edge.Deps{Client: client, Handlers: jobHandlers, Workspaces: ws, Sandboxes: sandboxes, Orphans: sandboxes, Clock: clock, Logger: logger})
	feedback.edge = e
	s.background(e.Run)
	return nil
}

// feedbackForwarder hands chat feedback to the edge, which is created
// after its job handlers.
type feedbackForwarder struct{ edge *edge.Edge }

func (f *feedbackForwarder) SendFeedback(ctx context.Context, jobID, text string) (string, error) {
	return f.edge.SendFeedback(ctx, jobID, text)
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
func loadWorkflows(ctx context.Context, dir string, types core.Lookup[core.NodeType], hint func(string) string, eval *expr.Evaluator, store core.WorkflowStore) ([]core.Workflow, error) {
	defs, probs, err := dsl.NewLoader(types, eval).WithUnknownTypeHint(hint).LoadDir(dir)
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

// labelEnsurer installs labels in repositories.
type labelEnsurer interface {
	Ensure(ctx context.Context, names []string) error
}

// ensureLabels installs the union of the labels of defs in the GitHub
// repositories; a failure is a warning, startup continues.
func ensureLabels(ctx context.Context, ints *integrations, defs []core.Workflow, logger *slog.Logger) {
	if ints.github == nil || ints.github.labels == nil {
		return
	}
	ensureLabelsWith(ctx, ints.github.labels, defs, logger)
}

func ensureLabelsWith(ctx context.Context, l labelEnsurer, defs []core.Workflow, logger *slog.Logger) {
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
	if err := l.Ensure(ctx, names); err != nil {
		logger.Warn("installing labels failed", "err", err)
	}
}

// capabilityRegistry are the capabilities an agent node can grant, by name.
func capabilityRegistry(egress core.EgressTunnel) map[string]core.Capability {
	reg := map[string]core.Capability{}
	for _, c := range []core.Capability{capabilities.CILogs{Tunnel: egress}} {
		reg[c.Name()] = c
	}
	return reg
}

// newJobHandlers registers one handler per job kind; it returns the names
// of the agents.
func newJobHandlers(ws *workspace.Git, sandboxes core.WorkflowRunSandboxes, collector *result.Collector, feedback handlers.FeedbackSender, egress core.EgressTunnel, cfg edgeConfig, logger *slog.Logger) (*core.Registry[core.JobHandler], []string, error) {
	agentCfgs := map[string]acp.AgentConfig{}
	for name, r := range cfg.Agents {
		agentCfgs[name] = acp.AgentConfig{Command: r.Command, Args: r.Args, Env: r.Env}
	}
	agent := acp.NewAgent(agentCfgs, logger)
	agentHandler := handlers.NewAgent(agent, sandboxes, collector, capabilityRegistry(egress), result.Reminder)
	reg := core.NewRegistry[core.JobHandler]()
	for _, h := range []struct {
		kind string
		h    core.JobHandler
	}{
		{"check", handlers.NewCheck(sandboxes)},
		{"git.sync-base", handlers.NewSyncBase(sandboxes)},
		{"git.rebase", handlers.NewRebase(sandboxes)},
		{"git.push", handlers.NewPush(sandboxes)},
		{"workspace.release", handlers.NewRelease(ws, sandboxes)},
		{"agent", agentHandler},
		{cp.ChatJobKind, handlers.NewChat(agent, sandboxes, collector, ws, feedback)},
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
