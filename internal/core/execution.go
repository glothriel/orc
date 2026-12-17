package core

import (
	"context"
	"time"
)

// TopicChild is the topic on which a child reports its end to its parent.
const TopicChild = "child"

// TopicSubscriptionPrefix prefixes the topic of a node run's subscription:
// "event:<node run id>". EventWaiter.Cancel sends the cancellation of a node
// run there (see Engine.Interrupt), so a node waiting on it, a wait, is cut
// short.
const TopicSubscriptionPrefix = "event:"

// TopicInterrupt is the topic on which a workflow run receives an interrupt
// (Interrupt).
const TopicInterrupt = "interrupt"

// PortInterrupted is the port taken by the node run in progress when
// its workflow run takes an interrupt. Every node has it; it is routed like
// any port (on, then defaults.on) and, unconnected, ends the workflow run.
const PortInterrupted = "interrupted"

// Interrupt is the message of TopicInterrupt.
type Interrupt struct {
	At time.Time
	// Cause is the event that caused the interrupt; nil for a manual one.
	Cause *InterruptCause `json:",omitempty"`
}

// InterruptCause is the event that interrupted a workflow run.
type InterruptCause struct {
	Type      string
	Subject   string
	DedupeKey string
	Actor     string
}

// ExecContext is everything a node type needs to execute one node run.
// Every side effect goes through Durable, Jobs or Events.
type ExecContext struct {
	WorkflowRun RunInput
	Workflow    Workflow
	Node        string
	Number      int
	// Prefix is "<node>#<number>", the prefix of durable step names.
	Prefix    string
	StartedAt time.Time
	// EventsSince starts the window of a wait node run: a wait accepts events
	// observed since then. For a later node run of a wait node it is when
	// that node's previous node run that subscribed ended (with an event, a
	// timeout or an interrupt), taken as the start of the node run after it:
	// an event that arrived while the workflow run worked since that wait (a
	// review posted during a long agent run) is not missed, one that wait
	// did not accept is not taken. For a wait node's first node run it is the
	// start of the workflow run's previous node run (StartedAt for the first
	// node run), so a human reacting to the previous node's effect before the
	// wait started is not lost, while what came during earlier nodes is
	// not taken.
	EventsSince time.Time
	// RunStartedAt is the creation time of the workflow run
	// (WorkflowRun.CreatedAt), the same after a replay.
	RunStartedAt time.Time
	// Consumed lists the dedupe keys of the events the workflow run already
	// consumed; a wait does not accept them again.
	Consumed []string
	// Pending are the workflow run's events received by earlier waits and not
	// taken (WorkflowRunState.Pending).
	Pending []Event
	// Env carries the JS library and the expression scope
	// (input, vars, nodes, event, failure).
	Env EvalEnv
	// Durable is the workflow run's workflow. Its Recv takes a pending
	// interrupt instead of waiting and returns ErrInterrupted, once per
	// workflow run: a node waiting for something cuts the wait short.
	Durable Durable
	Jobs    JobDispatcher
	Events  EventWaiter
	Eval    Evaluator
	// Interrupted reports whether the workflow run took an interrupt, taking
	// a pending one (durably), for nodes that decide something without
	// waiting (map: start no more items).
	Interrupted func(ctx context.Context) (bool, error)
	// Displace ends the unfinished async child of the node nodeID in this
	// workflow run before the child byChildID of node run number starts
	// (async with concurrency on_limit cancel); not durable, the node wraps
	// it in a step.
	Displace func(ctx context.Context, nodeID string, number int, byChildID string) error
}

// Outcome is the result of executing a node.
type Outcome struct {
	Port   string
	Output map[string]any
	Vars   map[string]any
	// Event is set by nodes that consumed a domain event (wait).
	Event *Event
	// Events are all the events the node consumed (a wait with batch);
	// Event is always the last of them.
	Events []Event
	// Leftover are events a wait received but did not take; the engine
	// keeps them as pending events of the workflow run.
	Leftover []Event
	// Waited: the node run subscribed to events and the subscription ended
	// (wait); the next node run of the same node accepts events observed
	// since the node run ended (ExecContext.EventsSince).
	Waited bool
	// Final ends the workflow run with the given status (end).
	Final *Final
	// Failed marks Port as a failure port of the node type (besides
	// failed and exhausted, which always are), e.g. invalid of map.
	Failed bool
}

// Final requests the end of the workflow run.
type Final struct {
	Status WorkflowRunStatus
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
