package core

import "time"

// TopicChild is the topic on which a child reports its end to its parent.
const TopicChild = "child"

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
	// EventsSince is the start of the previous node visit of the
	// instance (StartedAt for the first visit): a wait accepts events
	// observed since then, so a human reacting to the previous node's
	// effect before the wait node started is not lost.
	EventsSince time.Time
	// Consumed lists the dedupe keys of the events the instance already
	// consumed; a wait does not accept them again.
	Consumed []string
	// Env carries the JS library and the expression scope
	// (input, vars, nodes, event, failure).
	Env     EvalEnv
	Durable Durable
	Jobs    JobRunner
	Events  EventWaiter
	Eval    Evaluator
}

// Outcome is the result of executing a node.
type Outcome struct {
	Port   string
	Output map[string]any
	Vars   map[string]any
	// Event is set by nodes that consumed a domain event (wait).
	Event *Event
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
