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
}

// InstanceStatus is the closed set of instance statuses.
type InstanceStatus string

// Instance statuses.
const (
	InstanceRunning InstanceStatus = "running"
	InstanceSuccess InstanceStatus = "success"
	InstanceFailed  InstanceStatus = "failed"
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
	CreatedAt      time.Time
	UpdatedAt      time.Time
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
	// LastStartedAt is when the last node visit started; Consumed lists
	// the dedupe keys of the events consumed by wait visits, in order.
	LastStartedAt time.Time
	Consumed      []string
	// Failure is the last visit that left through a failure port; nil
	// when none or once that node left a later visit through another port.
	Failure *Failure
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
