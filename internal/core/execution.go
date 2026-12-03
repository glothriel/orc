package core

import (
	"context"
	"time"
)

// TopicChild is the topic on which a child reports its end to its parent.
const TopicChild = "child"

// TopicInterrupt is the topic on which an instance receives an interrupt
// (Interrupt).
const TopicInterrupt = "interrupt"

// PortInterrupted is the port taken by the node visit in progress when
// its instance takes an interrupt. Every node has it; it is routed like
// any port (on, then defaults.on) and, unconnected, ends the instance.
const PortInterrupted = "interrupted"

// Interrupt is the message of TopicInterrupt.
type Interrupt struct {
	At time.Time
}

// ExecContext is everything a node type needs to execute one visit.
// Every side effect goes through Durable, Jobs or Events.
type ExecContext struct {
	Instance   RunInput
	Definition Definition
	Node       string
	Visit      int
	// Prefix is "<node>#<visit>", the prefix of durable step names.
	Prefix    string
	StartedAt time.Time
	// EventsSince starts the window of a wait visit: a wait accepts events
	// observed since then. For a later visit of a wait node it is when
	// that node's previous visit that subscribed ended (with an event, a
	// timeout or an interrupt), taken as the start of the visit after it:
	// an event that arrived while the instance worked since that wait (a
	// review posted during a long agent run) is not missed, one that wait
	// did not accept is not taken. For a wait node's first visit it is the
	// start of the instance's previous node visit (StartedAt for the first
	// visit), so a human reacting to the previous node's effect before the
	// wait started is not lost, while what came during earlier nodes is
	// not taken.
	EventsSince time.Time
	// Consumed lists the dedupe keys of the events the instance already
	// consumed; a wait does not accept them again.
	Consumed []string
	// Pending are the instance's events received by earlier waits and not
	// taken (InstanceState.Pending).
	Pending []Event
	// Env carries the JS library and the expression scope
	// (input, vars, nodes, event, failure).
	Env EvalEnv
	// Durable is the instance's workflow. Its Recv takes a pending
	// interrupt instead of waiting and returns ErrInterrupted, once per
	// instance: a node waiting for something cuts the wait short.
	Durable Durable
	Jobs    JobRunner
	Events  EventWaiter
	Eval    Evaluator
	// Interrupted reports whether the instance took an interrupt, taking
	// a pending one (durably), for nodes that decide something without
	// waiting (map: start no more items).
	Interrupted func(ctx context.Context) (bool, error)
}

// Outcome is the result of executing a node.
type Outcome struct {
	Port   string
	Output map[string]any
	Vars   map[string]any
	// Event is set by nodes that consumed a domain event (wait).
	Event *Event
	// Leftover are events a wait received but did not take; the engine
	// keeps them as pending events of the instance.
	Leftover []Event
	// Waited: the visit subscribed to events and the subscription ended
	// (wait); the next visit of the same node accepts events observed
	// since the visit ended (ExecContext.EventsSince).
	Waited bool
	// Final ends the instance with the given status (end).
	Final *Final
	// Failed marks Port as a failure port of the node type (besides
	// failed and exhausted, which always are), e.g. invalid of map.
	Failed bool
}

// Final requests the end of the instance.
type Final struct {
	Status InstanceStatus
}

// EvalEnv is the input of an expression or script evaluation.
type EvalEnv struct {
	// Lib holds JS library sources, evaluated in order before the expression.
	Lib []string
	// Scope maps a global name (input, vars, nodes, event, item, ...) to a
	// JSON-compatible value.
	Scope map[string]any
}

// ExprInfo describes a compiled expression or script.
type ExprInfo struct {
	// NodeRefs lists ids referenced as nodes.X or nodes["X"].
	NodeRefs []string
}
