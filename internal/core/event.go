package core

import "time"

// Actor is who caused a domain event.
type Actor struct {
	Login string `json:"login"`
	Bot   bool   `json:"bot"`
}

// Event is a domain event computed by reconcile.
// The JSON form is the representation of the event in expressions
// (event.type, event.data.x) and in the output of the wait node.
type Event struct {
	Type      string         `json:"type"`
	Subject   string         `json:"subject"`
	Actor     Actor          `json:"actor"`
	Data      map[string]any `json:"data"`
	DedupeKey string         `json:"dedupe_key"`
	At        time.Time      `json:"at"`
}

// EntityRef identifies an external entity (PR, Jira issue).
type EntityRef struct {
	Source string
	Kind   string
	ID     string
}

// EntitySnapshot is the last known state of an external entity.
type EntitySnapshot struct {
	Ref     EntityRef
	Data    map[string]any
	TakenAt time.Time
}

// Subscription is an instance waiting for event types.
type Subscription struct {
	// ID is "<instance>/<node>/<visit>".
	ID         string
	InstanceID string
	Types      []string
	Match      map[string]any
	Since      time.Time
	// Exclude lists dedupe keys of events the instance already consumed.
	Exclude []string `json:",omitempty"`
}

// WaitRequest is what the wait node asks the event waiter for.
type WaitRequest struct {
	SubscriptionID string
	InstanceID     string
	Prefix         string
	Types          []string
	Match          map[string]any
	// Since is the start of the visit before the wait (see
	// ExecContext.EventsSince); Exclude are the events the instance
	// already consumed.
	Since   time.Time
	Exclude []string
	// Timeout of zero means wait forever.
	Timeout time.Duration
}

// WaitResult is the outcome of waiting for an event.
type WaitResult struct {
	Event    Event
	TimedOut bool
}

// PollCursor records how far a source was polled.
type PollCursor struct {
	Name string
	At   time.Time
}
