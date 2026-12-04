package core

import "time"

// RunInput is the input of the single durable workflow function.
type RunInput struct {
	InstanceID     string
	DefinitionHash string
	Input          map[string]any
	ParentID       string
	ParentNode     string
	Key            string
	Subject        string
	// TriggerKey is the dedupe key of the event that started the
	// instance (a trigger), consumed from its start: none of its waits
	// takes it.
	TriggerKey string `json:",omitempty"`
}

// InstanceStatus is the closed set of instance statuses.
type InstanceStatus string

// Instance statuses.
const (
	InstanceRunning InstanceStatus = "running"
	InstanceSuccess InstanceStatus = "success"
	InstanceFailed  InstanceStatus = "failed"
	// InstanceTerminated: stopped from the outside (terminate), not by
	// the workflow.
	InstanceTerminated InstanceStatus = "terminated"
	// InstanceInterrupted: interrupted from the outside (interrupt); the
	// workflow ended it through its interrupted route, or at once
	// without one.
	InstanceInterrupted InstanceStatus = "interrupted"
)

// Instance is one run of a definition.
type Instance struct {
	ID             string
	DefinitionName string
	DefinitionHash string
	ParentID       string
	ParentNode     string
	Key            string
	Subject        string
	Input          map[string]any
	Status         InstanceStatus
	Output         map[string]any
	Error          string
	// Archived hides a finished root (and its descendants) from the default
	// list; it is set by the archive service.
	Archived  bool `json:",omitempty"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

// InstanceEnd describes how an instance finished.
type InstanceEnd struct {
	Status InstanceStatus
	Output map[string]any
	Error  string
	At     time.Time
}

// InstanceFilter selects instances in InstanceReader.List.
type InstanceFilter struct {
	Status     InstanceStatus
	Definition string
	ParentID   string
	// RootsOnly limits the result to instances without a parent.
	RootsOnly bool
	// ChildrenOnly limits the result to instances with a parent.
	ChildrenOnly bool
}

// InstanceState is the interpreter state, derived from the journal.
type InstanceState struct {
	InstanceID string
	Node       string
	Steps      int
	Visits     map[string]int
	Budgets    map[string]int
	Vars       map[string]any
	Outputs    map[string]map[string]any
	// Ports holds the port taken by the last visit of each node.
	Ports map[string]string
	Event *Event
	// LastStartedAt is when the last node visit started. WaitEnded maps
	// a wait node to the end of its last visit that subscribed (the start
	// of the visit after it): the windows of waits
	// (ExecContext.EventsSince). Consumed lists the dedupe keys of the
	// events consumed by wait visits, in order.
	LastStartedAt time.Time
	WaitEnded     map[string]time.Time `json:",omitempty"`
	Consumed      []string
	// Pending are events a wait of the instance received but did not take
	// (WaitResult.Leftover), ordered by At; the next waits are offered
	// them first. A consumed event leaves the list; the instance's end
	// clears it.
	Pending []Event
	// Failure is the last visit that left through a failure port; nil
	// when none or once that node left a later visit through another port.
	Failure *Failure
	// Interrupted: the instance took an interrupt (TopicInterrupt); the
	// node visit in progress left through PortInterrupted and every end
	// is InstanceInterrupted.
	Interrupted bool `json:",omitempty"`
}

// Failure describes the last failed node visit of an instance. Its JSON
// form is the failure value in expressions (failure.node, failure.port,
// failure.budget.name, failure.error).
type Failure struct {
	Node  string `json:"node"`
	Visit int    `json:"visit"`
	Port  string `json:"port"`
	// Budget is set when the port is exhausted.
	Budget *FailureBudget `json:"budget"`
	// Error is the "error" string of the node output, if any.
	Error string `json:"error"`
}

// FailureBudget is the budget that ran out.
type FailureBudget struct {
	Name string `json:"name"`
	Max  int    `json:"max"`
}

// NodeRunStatus is the closed set of node run statuses.
type NodeRunStatus string

// Node run statuses.
const (
	NodeRunRunning NodeRunStatus = "running"
	NodeRunWaiting NodeRunStatus = "waiting"
	NodeRunDone    NodeRunStatus = "done"
	NodeRunFailed  NodeRunStatus = "failed"
	// NodeRunTerminated: the visit was in progress when its instance was
	// terminated.
	NodeRunTerminated NodeRunStatus = "terminated"
)

// NodeRun is one visit of a node (projection).
type NodeRun struct {
	InstanceID string
	NodeID     string
	Visit      int
	Status     NodeRunStatus
	Port       string
	Output     map[string]any
	JobID      string
	Edge       string
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
	// Subscribed is set on a wait visit once it subscribed to events (it
	// stays set after the subscription is removed), telling a wait that
	// is starting from one that is ending.
	Subscribed bool `json:",omitempty"`
}

// MapItemStatus is the closed set of map item statuses.
type MapItemStatus string

// Map item statuses.
const (
	MapItemPending MapItemStatus = "pending"
	MapItemRunning MapItemStatus = "running"
	MapItemDone    MapItemStatus = "done"
	MapItemFailed  MapItemStatus = "failed"
	MapItemBlocked MapItemStatus = "blocked"
)

// MapItemStatusOf is the status of a map item whose child instance ended
// with status s: done on success, failed on any other end (failed,
// terminated, interrupted).
func MapItemStatusOf(s InstanceStatus) MapItemStatus {
	if s == InstanceSuccess {
		return MapItemDone
	}
	return MapItemFailed
}

// MapExpansion is the frozen expansion of a map node.
type MapExpansion struct {
	InstanceID string
	NodeID     string
	Run        string
	RunHash    string
	Items      []MapItem
}

// MapItem is one element of a map expansion.
type MapItem struct {
	Key     string
	Needs   []string
	Group   string
	Item    any
	ChildID string
	Attempt int
	Status  MapItemStatus
	Output  map[string]any
}

// ChildResult is sent by a finished child instance to its parent on the
// "child" topic.
type ChildResult struct {
	InstanceID string
	Key        string
	Status     InstanceStatus
	Output     map[string]any
	Error      string
}
