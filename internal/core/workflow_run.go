package core

import (
	"fmt"
	"time"
)

// RunInput is the input of the single durable workflow function.
// The on_limit policies of Concurrency.
const (
	// ConcurrencyQueue makes children beyond Max wait and start FIFO.
	ConcurrencyQueue = "queue"
	// ConcurrencyCancel makes the newest child displace the running one; Max is 1.
	ConcurrencyCancel = "cancel"
)

// Concurrency limits how many child workflow runs of one async node run at
// once within one workflow run.
type Concurrency struct {
	Max     int
	OnLimit string
	// Partition is `<workflow run id>/<node id>`: children are counted per partition.
	Partition string
}

type RunInput struct {
	WorkflowRunID string
	WorkflowHash  string
	Input         map[string]any
	ParentID      string
	ParentNode    string
	Key           string
	Subject       string
	// TriggerKey is the dedupe key of the event that started the
	// workflow run (a trigger), consumed from its start: none of its waits
	// takes it.
	TriggerKey string `json:",omitempty"`
	// SandboxRunID is the sandbox owner: the workflow run whose ID names the
	// sandbox this workflow run's jobs run in. Empty means the run itself.
	SandboxRunID string `json:",omitempty"`
	// Image is the image inherited from the parent workflow run (the
	// parent's workflow-level sandbox.image); empty means none.
	Image string `json:",omitempty"`
	// Async marks an async child: its end is published as the event
	// async.finished (directed to the parent) instead of a TopicChild
	// message. ParentNodeRun is the node run of ParentNode that started it.
	Async         bool `json:",omitempty"`
	ParentNodeRun int  `json:",omitempty"`
	// Inline marks the child of an inline async node (the one-node
	// workflow built from `node:`).
	Inline bool `json:",omitempty"`
	// ResultNode is the node whose output is the output of the workflow run
	// when set; its "error" is the end error of a failed workflow run.
	ResultNode string `json:",omitempty"`
	// Concurrency limits the children of an async node; nil means no limit.
	Concurrency *Concurrency `json:",omitempty"`
	// Scope seeds the vars and node outputs of the workflow run.
	Scope *Scope `json:",omitempty"`
}

// Scope is the vars and node outputs a child workflow run starts with.
type Scope struct {
	Vars    map[string]any            `json:",omitempty"`
	Outputs map[string]map[string]any `json:",omitempty"`
}

// SandboxOwner returns the ID of the workflow run that owns the sandbox of
// this workflow run: SandboxRunID, else the run itself.
func (in RunInput) SandboxOwner() string {
	if in.SandboxRunID != "" {
		return in.SandboxRunID
	}
	return in.WorkflowRunID
}

// WorkflowRunStatus is the closed set of workflow run statuses.
type WorkflowRunStatus string

// WorkflowRun statuses.
const (
	WorkflowRunRunning WorkflowRunStatus = "running"
	WorkflowRunSuccess WorkflowRunStatus = "success"
	WorkflowRunFailed  WorkflowRunStatus = "failed"
	// WorkflowRunTerminated: stopped from the outside (terminate), not by
	// the workflow.
	WorkflowRunTerminated WorkflowRunStatus = "terminated"
	// WorkflowRunInterrupted: interrupted from the outside (interrupt); the
	// workflow ended it through its interrupted route, or at once
	// without one.
	WorkflowRunInterrupted WorkflowRunStatus = "interrupted"
)

// WorkflowRun is one run of a workflow.
type WorkflowRun struct {
	ID           string
	WorkflowName string
	WorkflowHash string
	ParentID     string
	ParentNode   string
	Key          string
	Subject      string
	Input        map[string]any
	Status       WorkflowRunStatus
	Output       map[string]any
	Error        string
	// Archived hides a finished root (and its descendants) from the default
	// list; it is set by the archive service.
	Archived bool `json:",omitempty"`
	// SandboxRunID is the sandbox owner; empty means the run itself.
	SandboxRunID string `json:",omitempty"`
	// Async, ParentNodeRun, Inline and ResultNode are the markers of RunInput.
	Async         bool   `json:",omitempty"`
	ParentNodeRun int    `json:",omitempty"`
	Inline        bool   `json:",omitempty"`
	ResultNode    string `json:",omitempty"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// SandboxOwner returns the ID of the workflow run that owns the sandbox of
// this workflow run: SandboxRunID, else the run itself.
func (r WorkflowRun) SandboxOwner() string {
	if r.SandboxRunID != "" {
		return r.SandboxRunID
	}
	return r.ID
}

// WorkflowRunEnd describes how a workflow run finished.
type WorkflowRunEnd struct {
	Status WorkflowRunStatus
	Output map[string]any
	Error  string
	At     time.Time
}

// WorkflowRunFilter selects workflow runs in WorkflowRunReader.List.
type WorkflowRunFilter struct {
	Status   WorkflowRunStatus
	Workflow string
	ParentID string
	// RootsOnly limits the result to workflow runs without a parent.
	RootsOnly bool
	// ChildrenOnly limits the result to workflow runs with a parent.
	ChildrenOnly bool
}

// WorkflowRunState is the interpreter state, derived from the journal.
type WorkflowRunState struct {
	WorkflowRunID string
	Node          string
	Steps         int
	NodeRuns      map[string]int
	Budgets       map[string]int
	Vars          map[string]any
	Outputs       map[string]map[string]any
	// Ports holds the port taken by the last node run of each node.
	Ports map[string]string
	// LastStartedAt is when the last node run started. WaitEnded maps
	// a wait node to the end of its last node run that subscribed (the start
	// of the node run after it): the windows of waits
	// (ExecContext.EventsSince). Consumed lists the dedupe keys of the
	// events consumed by wait node runs, in order.
	LastStartedAt time.Time
	WaitEnded     map[string]time.Time `json:",omitempty"`
	Consumed      []string
	// Pending are events a wait of the workflow run received but did not take
	// (WaitResult.Leftover), ordered by At; the next waits are offered
	// them first. A consumed event leaves the list; the workflow run's end
	// clears it.
	Pending []Event
	// Failure is the last node run that left through a failure port; nil
	// when none or once that node left a later node run through another port.
	Failure *Failure
	// Interrupted: the workflow run took an interrupt (TopicInterrupt); the
	// node run in progress left through PortInterrupted and every end
	// is WorkflowRunInterrupted.
	Interrupted bool `json:",omitempty"`
	// InterruptedBy is the cause of the interrupt the workflow run took;
	// nil for a manual interrupt. The first cause stays.
	InterruptedBy *InterruptCause `json:",omitempty"`
}

// Failure describes the last failed node run of a workflow run. Its JSON
// form is the failure value in expressions (failure.node, failure.port,
// failure.budget.name, failure.error).
type Failure struct {
	Node   string `json:"node"`
	Number int    `json:"number"`
	Port   string `json:"port"`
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
	// NodeRunTerminated: the node run was in progress when its workflow run was
	// terminated.
	NodeRunTerminated NodeRunStatus = "terminated"
)

// NodeRun is one node run of a node (projection).
type NodeRun struct {
	WorkflowRunID string
	NodeID        string
	Number        int
	Status        NodeRunStatus
	Port          string
	Output        map[string]any
	JobID         string
	Worker        string
	Error         string
	StartedAt     time.Time
	FinishedAt    time.Time
	// Subscribed is set on a wait node run once it subscribed to events (it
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

// MapItemStatusOf is the status of a map item whose child workflow run ended
// with status s: done on success, failed on any other end (failed,
// terminated, interrupted).
func MapItemStatusOf(s WorkflowRunStatus) MapItemStatus {
	if s == WorkflowRunSuccess {
		return MapItemDone
	}
	return MapItemFailed
}

// MapExpansion is the frozen expansion of a map node.
type MapExpansion struct {
	WorkflowRunID string
	NodeID        string
	Run           string
	RunHash       string
	Items         []MapItem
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

// MapChildID is the deterministic ID of the child workflow run of an attempt
// of a map item: `<run>/<node>/<key>`, with `@N` from attempt 2.
func MapChildID(runID, nodeID, key string, attempt int) string {
	id := runID + "/" + nodeID + "/" + key
	if attempt > 1 {
		id = fmt.Sprintf("%s@%d", id, attempt)
	}
	return id
}

// ChildResult is sent by a finished child workflow run to its parent on the
// "child" topic.
type ChildResult struct {
	WorkflowRunID string
	Key           string
	Status        WorkflowRunStatus
	Output        map[string]any
	Error         string
}
