package core

import "time"

// Actor is who caused a domain event.
type Actor struct {
	Login string `json:"login"`
	Bot   bool   `json:"bot"`
	// Untrusted marks a human author who is not a trusted author of the
	// repository (see author: humans).
	Untrusted bool `json:"untrusted,omitempty"`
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
	// WorkflowRun directs the event to one workflow run: only its subscriptions
	// receive it and it starts no workflow run. Empty: a domain event that
	// every matching subscription and trigger receives.
	WorkflowRun string `json:"workflow_run,omitempty"`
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

// Subscription is a workflow run waiting for event types.
type Subscription struct {
	// ID is "<workflow run>/<node>/<number>".
	ID            string
	WorkflowRunID string
	Events        []EventFilter
	Since         time.Time
	// Exclude lists dedupe keys of events the workflow run already consumed.
	Exclude []string `json:",omitempty"`
}

// EventFilter selects the events of one type whose fields satisfy Match
// (see events.Matches).
type EventFilter struct {
	Type  string
	Match map[string]any `json:",omitempty"`
	// Whole makes the filter accept events whatever the Since of its
	// subscription: the scans of subscribe and unsubscribe start at the
	// creation of the workflow run (WaitRequest.RunStartedAt).
	Whole bool `json:",omitempty"`
}

// Types returns the event types of a subscription, in order.
func (s Subscription) Types() []string {
	out := make([]string, len(s.Events))
	for i, f := range s.Events {
		out[i] = f.Type
	}
	return out
}

// Filter returns the subscription's filter of an event type.
func (s Subscription) Filter(typ string) (EventFilter, bool) {
	for _, f := range s.Events {
		if f.Type == typ {
			return f, true
		}
	}
	return EventFilter{}, false
}

// WaitRequest is what the wait node asks the event waiter for.
type WaitRequest struct {
	SubscriptionID string
	WorkflowRunID  string
	// Node and Number name the wait node run; its node run is marked
	// Subscribed when the wait subscribes (when set).
	Node   string
	Number int
	Prefix string
	Events []EventFilter
	// Batch, when set, makes the wait take several events of one entry.
	Batch *WaitBatch
	// Since starts the window of the wait node run (see
	// ExecContext.EventsSince); Exclude are the events the workflow run
	// already consumed.
	Since   time.Time
	Exclude []string
	// RunStartedAt is where the scans start for an EventFilter with Whole.
	RunStartedAt time.Time
	// Timeout of zero means wait forever.
	Timeout time.Duration
	// Pending are events earlier waits of the workflow run received but did
	// not take (see WorkflowRunState.Pending); the wait takes the earliest it
	// accepts before subscribing, whatever Since says.
	Pending []Event
	// Priority, when set, ranks an event the wait accepts: the highest wins.
	// It is nil when no entry has a priority. It is pure: the same event
	// gives the same value.
	Priority func(Event) (int, error)
}

// WaitBatch are the settings of a wait's batch key: Max events at most;
// with Quiet and MaxDelay, collecting goes on until Quiet passes without an
// event or MaxDelay after the first one.
type WaitBatch struct {
	Max      int
	Quiet    time.Duration
	MaxDelay time.Duration
}

// WaitResult is the outcome of waiting for an event.
type WaitResult struct {
	Event Event
	// Events is the whole batch, oldest first (only for a wait with Batch).
	Events []Event
	// FromPending: Event is one of WaitRequest.Pending, taken without
	// subscribing; the wait looked at no other event.
	FromPending bool
	TimedOut    bool
	// Interrupted: the wait was cut short, by an interrupt of its
	// workflow run (ErrInterrupted from Recv) or by EventWaiter.Cancel.
	Interrupted bool
	// Leftover are the other events the subscription accepted and did not
	// take (several arrived together, or one came while the wait was
	// ending); they become pending events of the workflow run.
	Leftover []Event
}

// PollCursor records how far a source was polled.
type PollCursor struct {
	Name string
	At   time.Time
}

// EventAsyncFinished is the type of the event an async child workflow run
// publishes when it ends, directed to its parent workflow run.
const EventAsyncFinished = "async.finished"

// AsyncFinishedEvent builds the event async.finished from the record of an
// ended async child workflow run: directed to the parent, with the child's
// id as dedupe key. Data: status (the child's workflow run status), output,
// error, workflow_run_id, node (the async node) and node_run.
func AsyncFinishedEvent(child WorkflowRun, at time.Time) Event {
	output := child.Output
	if output == nil {
		output = map[string]any{}
	}
	return Event{
		Type: EventAsyncFinished, Subject: child.Subject, DedupeKey: child.ID, At: at, WorkflowRun: child.ParentID,
		Data: map[string]any{
			"status": string(child.Status), "output": output, "error": child.Error,
			"workflow_run_id": child.ID, "node": child.ParentNode, "node_run": child.ParentNodeRun,
		},
	}
}
