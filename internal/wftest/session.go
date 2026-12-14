package wftest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"orc/internal/core"
	"orc/internal/engine"
)

// idleTimeout bounds the wall time of waiting for the engine to go idle, so a
// test never hangs (a fake that loops forever on real time, a bug).
const idleTimeout = 30 * time.Second

// Spec is one workflow test: the workflow, its input and the fakes.
type Spec struct {
	// Types builds the node types (required).
	Types TypesFactory
	// Workflows are the workflows known to the run: Workflow and the ones a
	// map node starts.
	Workflows []core.Workflow
	// Workflow names the workflow to run.
	Workflow string
	Input    map[string]any
	Subject  string
	// Events are delivered at the start of the workflow run.
	Events []core.Event
	Fakes  []Fake
	// MaxSteps overrides the engine's step limit when > 0.
	MaxSteps int
}

type waitRule struct {
	node  nodeRef
	event core.Event
	fired bool
}

// Session is a workflow run in progress: tests continue it with Advance and
// Emit and read it with Result.
type Session struct {
	env       *Env
	spec      Spec
	runID     string
	trace     *trace
	nodeRuns  *orderedNodeRuns
	nodeFakes []NodeFake
	jobFakes  []JobFake
	after     map[nodeRef][]core.Event
	waiting   []*waitRule
	seq       atomic.Int64
}

// Start runs the workflow of spec until the engine is idle (finished, or
// waiting for an event or a timeout) and returns the session.
func Start(ctx context.Context, spec Spec) (*Session, error) {
	s := &Session{spec: spec, runID: "wf-1", trace: newTrace(), after: map[nodeRef][]core.Event{}}
	if err := s.collect(spec.Fakes); err != nil {
		return nil, err
	}
	env, err := NewEnv(EnvOptions{
		Types: func(maps core.MapStore, defs core.WorkflowStore) (core.Lookup[core.NodeType], error) {
			inner, err := spec.Types(maps, defs)
			if err != nil {
				return nil, err
			}
			return typeLookup{inner: inner, s: s}, nil
		},
		MaxSteps: spec.MaxSteps,
		Override: func(d *engine.Deps) {
			s.nodeRuns = newOrderedNodeRuns(d.NodeRuns)
			d.NodeRuns = s.nodeRuns
		},
	})
	if err != nil {
		return nil, err
	}
	s.env = env
	if err := s.setup(ctx); err != nil {
		_ = env.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) collect(fakes []Fake) error {
	for _, f := range fakes {
		switch f := f.(type) {
		case NodeFake:
			if (f.Node == "") == (f.Type == "") || f.Behavior == nil {
				return errors.New("a node fake names a node or a type, and has a behavior")
			}
			s.nodeFakes = append(s.nodeFakes, f)
		case JobFake:
			if (f.Node == "") == (f.Type == "") || f.Behavior == nil {
				return errors.New("a job fake names a node or a type, and has a behavior")
			}
			s.jobFakes = append(s.jobFakes, f)
		case EmitRule:
			if (f.After == "") == (f.WhenWaiting == "") {
				return errors.New("an emit rule has after or whenWaiting")
			}
			if f.After != "" {
				node, n, err := parseRef(f.After)
				if err != nil {
					return fmt.Errorf("after: %w", err)
				}
				s.after[nodeRef{node, n}] = append(s.after[nodeRef{node, n}], f.Event)
				continue
			}
			node, n, err := parseRef(f.WhenWaiting)
			if err != nil {
				return fmt.Errorf("whenWaiting: %w", err)
			}
			s.waiting = append(s.waiting, &waitRule{node: nodeRef{node, n}, event: f.Event})
		default:
			return fmt.Errorf("unknown fake %T", f)
		}
	}
	return nil
}

// checkFakes fails a fake naming a node or a node type that does not exist.
func (s *Session) checkFakes() error {
	nodes := map[string]bool{}
	for _, w := range s.spec.Workflows {
		for _, n := range w.Nodes {
			nodes[n.ID] = true
		}
	}
	var bad []string
	node := func(id string) {
		if id != "" && !nodes[id] {
			bad = append(bad, fmt.Sprintf("fake for unknown node %q", id))
		}
	}
	typ := func(t string) {
		if _, ok := s.env.Types.Get(t); t != "" && !ok {
			bad = append(bad, fmt.Sprintf("fake for unknown node type %q", t))
		}
	}
	for _, f := range s.nodeFakes {
		node(f.Node)
		typ(f.Type)
	}
	for _, f := range s.jobFakes {
		node(f.Node)
		typ(f.Type)
	}
	for r := range s.after {
		node(r.node)
	}
	for _, r := range s.waiting {
		node(r.node.node)
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

func (s *Session) setup(ctx context.Context) error {
	if err := s.checkFakes(); err != nil {
		return err
	}
	for _, w := range s.spec.Workflows {
		if w.Hash == "" {
			w.Hash = fmt.Sprintf("wftest-%s-%d", w.Name, w.Version)
		}
		if err := s.env.Defs.Put(ctx, w); err != nil {
			return fmt.Errorf("store workflow %s: %w", w.Name, err)
		}
	}
	def, err := s.env.Defs.Latest(ctx, s.spec.Workflow)
	if err != nil {
		return fmt.Errorf("workflow %q is not among the workflows of the test: %w", s.spec.Workflow, err)
	}
	in := core.RunInput{WorkflowRunID: s.runID, WorkflowHash: def.Hash, Input: s.spec.Input, Subject: s.spec.Subject}
	if err := s.env.Host.Start(ctx, in); err != nil {
		return fmt.Errorf("start workflow run: %w", err)
	}
	for _, ev := range s.spec.Events {
		if err := s.publish(ctx, ev); err != nil {
			return err
		}
	}
	return s.settle(ctx)
}

// publish stores the event in the inbox and routes it to the waits through
// the real router.
func (s *Session) publish(ctx context.Context, ev core.Event) error {
	if ev.Subject == "" {
		ev.Subject = s.spec.Subject
	}
	if ev.At.IsZero() {
		ev.At = s.env.Clock.Now()
	}
	if ev.DedupeKey == "" {
		ev.DedupeKey = fmt.Sprintf("wftest-%d", s.seq.Add(1))
	}
	if _, err := s.env.Inbox.Add(ctx, ev); err != nil {
		return fmt.Errorf("event %s: %w", ev.Type, err)
	}
	s.trace.emit(ev)
	if err := s.env.Router.Route(ctx, ev); err != nil {
		return fmt.Errorf("route event %s: %w", ev.Type, err)
	}
	if err := s.env.Inbox.MarkRouted(ctx, ev.DedupeKey); err != nil {
		return fmt.Errorf("event %s: %w", ev.Type, err)
	}
	return nil
}

// settle waits until the engine is idle, fires the whenWaiting rules of wait
// node runs that subscribed, and repeats until none fires.
func (s *Session) settle(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()
	for {
		if err := s.env.Host.WaitIdle(ctx); err != nil {
			return fmt.Errorf("the workflow run does not go idle: %w", err)
		}
		fired, err := s.fireWaiting(ctx)
		if err != nil {
			return err
		}
		if !fired {
			return nil
		}
	}
}

func (s *Session) fireWaiting(ctx context.Context) (bool, error) {
	var fired bool
	for _, r := range s.waiting {
		if r.fired {
			continue
		}
		ok, err := s.waitingNow(ctx, r.node)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		r.fired = true
		fired = true
		if err := s.publish(ctx, r.event); err != nil {
			return false, err
		}
		if err := s.env.Host.WaitIdle(ctx); err != nil {
			return false, fmt.Errorf("the workflow run does not go idle: %w", err)
		}
	}
	return fired, nil
}

// waitingNow reports whether the node run subscribed and has not ended.
func (s *Session) waitingNow(ctx context.Context, ref nodeRef) (bool, error) {
	runs, err := s.workflowRuns(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range runs {
		list, err := s.nodeRuns.List(ctx, id)
		if err != nil {
			return false, fmt.Errorf("node runs: %w", err)
		}
		for _, nr := range list {
			if nr.NodeID == ref.node && nr.Number == ref.number && nr.Subscribed && isOpen(nr.Status) {
				return true, nil
			}
		}
	}
	return false, nil
}

func isOpen(st core.NodeRunStatus) bool {
	return st == core.NodeRunRunning || st == core.NodeRunWaiting
}

// workflowRuns lists the IDs of the root workflow run and its descendants,
// parents first.
func (s *Session) workflowRuns(ctx context.Context) ([]string, error) {
	ids := []string{s.runID}
	for i := 0; i < len(ids); i++ {
		kids, err := s.env.Runs.List(ctx, core.WorkflowRunFilter{ParentID: ids[i]})
		if err != nil {
			return nil, fmt.Errorf("child workflow runs: %w", err)
		}
		for _, k := range kids {
			ids = append(ids, k.ID)
		}
	}
	return ids, nil
}

// Advance moves the fake clock by d, which fires the wait timeouts that fall
// due, and waits until the engine is idle again.
func (s *Session) Advance(d time.Duration) error {
	s.env.Clock.Advance(d)
	return s.settle(context.Background())
}

// Emit publishes the event through the router and waits until the engine is
// idle again.
func (s *Session) Emit(ev core.Event) error {
	if err := s.publish(context.Background(), ev); err != nil {
		return err
	}
	return s.settle(context.Background())
}

// Close stops the session's host.
func (s *Session) Close() error { return s.env.Close() }
