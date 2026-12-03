package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"orc/internal/agent/acp"
	"orc/internal/agent/result"
	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/dsl"
	durabledbos "orc/internal/durable/dbos"
	"orc/internal/edge"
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
	clock    core.Clock
	events   *eventsRuntime
	cpCfg    cpConfig
	logger   *slog.Logger
	runCtx   context.Context //nolint:containedctx // lifetime of the background goroutines
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	// stopper terminates and interrupts instances (engine on host).
	stopper cp.InstanceStopper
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
	registry := cp.NewRegistry(cp.RegistryDeps{Jobs: db.Jobs(), Events: pub.JobEvents(db.JobEvents()), Results: results, Server: server, Clock: clock, Logger: logger})
	dispatcher := cp.NewDispatcher(cp.DispatcherDeps{Registry: registry, Jobs: db.Jobs(), Affinity: db.Affinity(), Server: server, Clock: clock, Logger: logger})
	instances := pub.Instances(cp.NewReleasingInstances(db.Instances(), cp.ReleaseDeps{Affinity: db.Affinity(), Server: server, Clock: clock, Logger: logger}), db.Instances())
	s.hub, s.registry, s.clock = hub, registry, clock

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
	types, err := newNodeTypes(deps{maps: maps, defs: db.Definitions(), contract: newContract(), github: ints.github, jira: ints.jira})
	if err != nil {
		return nil, err
	}
	defs, err := loadDefinitions(ctx, cpCfg.DefinitionsDir, types, eval, db.Definitions())
	if err != nil {
		return nil, err
	}
	eng := engine.New(engine.Deps{Types: types, Defs: db.Definitions(), Instances: instances, Reader: db.Instances(), NodeRuns: pub.NodeRuns(db.NodeRuns()), Maps: maps,
		Eval: eval, Jobs: dispatcher, Events: events.NewWaiter(db.Subscriptions(), db.Inbox(), results), Clock: clock, Logger: logger})
	poll, err := cpCfg.dbosPollInterval()
	if err != nil {
		return nil, err
	}
	host, err = durabledbos.New(ctx, durabledbos.Config{DatabaseURL: dbosURL, Logger: logger, PollInterval: poll}, eng.RunInstance)
	if err != nil {
		return nil, err
	}
	s.host = host
	s.stopper = stopper{eng: eng, host: host}
	s.events = newEventsRuntime(db, host, ints, defs, eval, clock, logger)
	s.chats = cp.NewChatService(cp.ChatDeps{Chats: db.Chats(), NodeRuns: db.NodeRuns(), Jobs: db.Jobs(), Registry: registry,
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
	clock, exec := sys.NewClock(), sys.NewExec()
	ws := workspace.New(exec, edgeCfg.Root, edgeCfg.GitURL, dsl.ParseManifest)
	collector, err := newCollector(edgeCfg, logger)
	if err != nil {
		return err
	}
	if err := collector.Listen(ctx); err != nil {
		return err
	}
	driver, err := sandboxDriver(edgeCfg)
	if err != nil {
		return err
	}
	sandboxes := edge.EgressDriver{Driver: driver, Tunnel: egress, Services: edgeCfg.Sandbox.Services, Logger: logger}
	feedback := &feedbackForwarder{}
	jobHandlers, runners, err := newJobHandlers(exec, ws, sandboxes, collector, feedback, edgeCfg, logger)
	if err != nil {
		return err
	}
	e := edge.New(edge.Config{ID: edgeCfg.ID, Version: version, Repos: edgeCfg.Repos, Runners: runners, Root: edgeCfg.Root, MaxJobs: edgeCfg.MaxJobs},
		edge.Deps{Client: client, Handlers: jobHandlers, Workspaces: ws, Clock: clock, Logger: logger})
	feedback.edge = e
	s.background(collector.Serve)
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

// loadDefinitions validates the definitions directory and stores every
// definition.
func loadDefinitions(ctx context.Context, dir string, types core.Lookup[core.NodeType], eval *expr.Evaluator, store core.DefinitionStore) ([]core.Definition, error) {
	defs, probs, err := dsl.NewLoader(types, eval).LoadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("definitions: %w", err)
	}
	if len(probs) > 0 {
		msg := ""
		for _, p := range probs {
			msg += "\n" + p.String()
		}
		return nil, fmt.Errorf("%w: definitions in %s:%s", errValidation, dir, msg)
	}
	for _, d := range defs {
		if err := store.Put(ctx, d); err != nil {
			return nil, fmt.Errorf("store definition %s: %w", d.Name, err)
		}
	}
	return defs, nil
}

// newCollector returns the submit_result collector of the edge.
func newCollector(cfg edgeConfig, logger *slog.Logger) (*result.Collector, error) {
	command := cfg.MCPCommand
	if command == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("orc executable: %w", err)
		}
		command = exe
	}
	return result.NewCollector(filepath.Join(cfg.Root, "run", "result.sock"), command, logger), nil
}

// newJobHandlers registers one handler per job kind; it returns the names
// of the agent runners.
func newJobHandlers(exec core.Exec, ws *workspace.Git, sandboxes core.SandboxDriver, collector *result.Collector, feedback handlers.FeedbackSender, cfg edgeConfig, logger *slog.Logger) (*core.Registry[core.JobHandler], []string, error) {
	runnerCfgs := map[string]acp.RunnerConfig{}
	for name, r := range cfg.Runners {
		runnerCfgs[name] = acp.RunnerConfig{Command: r.Command, Args: r.Args, Env: r.Env}
	}
	runner := acp.NewRunner(runnerCfgs, logger)
	agentHandler := handlers.NewAgent(runner, sandboxes, collector, exec, result.Reminder)
	reg := core.NewRegistry[core.JobHandler]()
	for _, h := range []struct {
		kind string
		h    core.JobHandler
	}{
		{"check", handlers.NewCheck(exec)},
		{"git.sync-base", handlers.NewSyncBase(exec)},
		{"git.rebase", handlers.NewRebase(exec)},
		{"git.push", handlers.NewPush(exec)},
		{"workspace.release", handlers.NewRelease(ws)},
		{"agent", agentHandler},
		{cp.ChatJobKind, handlers.NewChat(runner, sandboxes, collector, ws, feedback)},
	} {
		if err := reg.Register(h.kind, h.h); err != nil {
			return nil, nil, err
		}
	}
	runners := make([]string, 0, len(cfg.Runners))
	for name := range cfg.Runners {
		runners = append(runners, name)
	}
	sort.Strings(runners)
	return reg, runners, nil
}

// stopper is the cp.InstanceStopper: the engine on the workflow host.
type stopper struct {
	eng  *engine.Engine
	host core.Workflows
}

func (s stopper) Terminate(ctx context.Context, id string) error {
	return s.eng.Terminate(ctx, s.host, id)
}

func (s stopper) Interrupt(ctx context.Context, id string) error {
	return s.eng.Interrupt(ctx, s.host, id)
}

type messageSenderFunc func(ctx context.Context, id, topic string, msg any) error

func (f messageSenderFunc) Send(ctx context.Context, id, topic string, msg any) error {
	return f(ctx, id, topic, msg)
}
