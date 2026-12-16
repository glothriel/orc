package cp

import (
	"encoding/json"
	"sort"
	"time"

	"orc/internal/core"
)

// JSON views of the read API and of the SSE messages. Core types carry no
// JSON tags; the API owns its wire format.

// WorkflowRunView is a workflow run in the API.
type WorkflowRunView struct {
	ID         string `json:"id"`
	Workflow   string `json:"workflow"`
	Hash       string `json:"workflow_hash"`
	Archived   bool   `json:"archived,omitempty"`
	ParentID   string `json:"parent_id,omitempty"`
	ParentNode string `json:"parent_node,omitempty"`
	Key        string `json:"key,omitempty"`
	Subject    string `json:"subject"`
	// Title is the workflow's title template rendered with the input;
	// empty when the workflow has none.
	Title     string         `json:"title,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	Status    string         `json:"status"`
	Output    map[string]any `json:"output,omitempty"`
	Error     string         `json:"error,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	// Attention is nil for a workflow run without state.
	Attention *AttentionView `json:"attention,omitempty"`
	// SubjectLink is the link of the subject, from the first subject linker
	// that knows it; omitted when the subject has no linker. Links keeps it
	// and adds the output and child links.
	SubjectLink *core.Link `json:"subject_link,omitempty"`
	// Links point to external systems (the subject, outputs, children).
	Links []core.Link `json:"links,omitempty"`
	// Tree mode only (GET /api/workflow-runs?tree=1): the map descendants, the
	// descendants per attention state.
	Children []WorkflowRunView `json:"children,omitempty"`
	Counts   map[string]int    `json:"counts,omitempty"`
}

// StateView is the interpreter state of a workflow run.
type StateView struct {
	Node     string                    `json:"node"`
	Steps    int                       `json:"steps"`
	NodeRuns map[string]int            `json:"node_runs"`
	Budgets  map[string]int            `json:"budgets"`
	Vars     map[string]any            `json:"vars"`
	Outputs  map[string]map[string]any `json:"outputs"`
	Ports    map[string]string         `json:"ports"`
	Failure  *core.Failure             `json:"failure"`
	// PendingEvents counts events a wait received but did not take, kept
	// for the next waits (WorkflowRunState.Pending).
	PendingEvents int `json:"pending_events"`
	// Interrupted: the workflow run took an interrupt and follows its
	// interrupted route.
	Interrupted bool `json:"interrupted"`
	// InterruptedBy: the event that caused the interrupt; absent for a
	// manual interrupt.
	InterruptedBy *InterruptCauseView `json:"interrupted_by,omitempty"`
}

// InterruptCauseView is the event that interrupted a workflow run.
type InterruptCauseView struct {
	Type      string `json:"type"`
	Subject   string `json:"subject"`
	DedupeKey string `json:"dedupe_key"`
	Actor     string `json:"actor"`
}

// NodeRunView is one node run of a node.
type NodeRunView struct {
	Node   string         `json:"node"`
	Number int            `json:"number"`
	Status string         `json:"status"`
	Port   string         `json:"port,omitempty"`
	Output map[string]any `json:"output,omitempty"`
	JobID  string         `json:"job_id,omitempty"`
	Worker string         `json:"worker,omitempty"`
	Error  string         `json:"error,omitempty"`
	// Waiting says why the running node's job is not assigned to a worker yet.
	Waiting    string     `json:"waiting,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Links come from the outputs the node type declares as links.
	Links []core.Link `json:"links,omitempty"`
	// Effects come from the outputs of node types that implement OutputEffector.
	Effects []core.Effect `json:"effects,omitempty"`
}

// MapView is the expansion of a map node.
type MapView struct {
	Node  string        `json:"node"`
	Run   string        `json:"run"`
	Items []MapItemView `json:"items"`
}

// MapItemView is one item of a map expansion.
type MapItemView struct {
	Key     string         `json:"key"`
	Needs   []string       `json:"needs"`
	Group   string         `json:"group,omitempty"`
	ChildID string         `json:"child_id,omitempty"`
	Attempt int            `json:"attempt,omitempty"`
	Status  string         `json:"status"`
	Output  map[string]any `json:"output,omitempty"`
	// Attention is the child's while it runs or once it failed (why).
	Attention *AttentionView `json:"attention,omitempty"`
}

// WorkflowView is the graph of a workflow: nodes with ports and the
// edges between them.
type WorkflowView struct {
	Name  string     `json:"name"`
	Hash  string     `json:"hash"`
	Nodes []NodeView `json:"nodes"`
	Edges []EdgeView `json:"edges"`
	// Defaults is the workflow's defaults; absent when it has none.
	Defaults *DefaultsView `json:"defaults,omitempty"`
}

// DefaultsView is the workflow-wide defaults: On maps a port to the node
// that every node without its own route for it goes to.
type DefaultsView struct {
	On map[string]string `json:"on,omitempty"`
}

// NodeView is a node of the graph.
type NodeView struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Ports     []string       `json:"ports"`
	Budget    string         `json:"budget,omitempty"`
	BudgetMax int            `json:"budget_max,omitempty"`
	Attrs     map[string]any `json:"attrs,omitempty"`
	// Sandbox is the sandbox the node declares; absent when none.
	Sandbox map[string]any `json:"sandbox,omitempty"`
}

// RepoView is one repository of a job's workspace, without its manifest.
type RepoView struct {
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	From     string `json:"from"`
	ReadOnly bool   `json:"read_only"`
}

// JobWorkspaceView is GET /api/jobs/{id}/workspace.
type JobWorkspaceView struct {
	Repos []RepoView `json:"repos"`
}

// EdgeView is the transition from a node's port to another node.
type EdgeView struct {
	From string `json:"from"`
	Port string `json:"port"`
	To   string `json:"to"`
}

// WorkflowRunDetail is GET /api/workflow-runs/{id}.
type WorkflowRunDetail struct {
	WorkflowRun WorkflowRunView `json:"workflow_run"`
	State       *StateView      `json:"state"`
	Workflow    WorkflowView    `json:"workflow"`
	NodeRuns    []NodeRunView   `json:"node_runs"`
	Maps        []MapView       `json:"maps"`
	// Asyncs are the child workflow runs of the async nodes, empty when none.
	Asyncs []AsyncView `json:"asyncs"`
}

// AsyncView is one child workflow run that an async node run started.
type AsyncView struct {
	Node    string         `json:"node"`
	NodeRun int            `json:"node_run"`
	ChildID string         `json:"child_id"`
	Status  string         `json:"status"`
	Error   string         `json:"error,omitempty"`
	Output  map[string]any `json:"output,omitempty"`
	// Inline marks the child of an inline async node (`node:`).
	Inline bool `json:"inline,omitempty"`
	// JobID is the job of the inner node of an inline child.
	JobID string `json:"job_id,omitempty"`
	// Attention is the child's while it runs or once it failed (why).
	Attention *AttentionView `json:"attention,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// JobEventView is one job progress event.
type JobEventView struct {
	Seq  int64           `json:"seq"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

// WorkerInfoView is a row of GET /api/workers.
type WorkerInfoView struct {
	ID         string    `json:"id"`
	Version    string    `json:"version"`
	Repos      []string  `json:"repos"`
	Agents     []string  `json:"agents"`
	Connected  bool      `json:"connected"`
	ActiveJobs int       `json:"active_jobs"`
	LastSeen   time.Time `json:"last_seen"`
}

func workflowRunView(i core.WorkflowRun) WorkflowRunView {
	return WorkflowRunView{ID: i.ID, Workflow: i.WorkflowName, Hash: i.WorkflowHash, ParentID: i.ParentID, ParentNode: i.ParentNode,
		Key: i.Key, Archived: i.Archived, Subject: i.Subject, Input: i.Input, Status: string(i.Status), Output: i.Output, Error: i.Error,
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt}
}

func stateView(s core.WorkflowRunState) StateView {
	return StateView{Node: s.Node, Steps: s.Steps, NodeRuns: s.NodeRuns, Budgets: s.Budgets, Vars: s.Vars,
		Outputs: s.Outputs, Ports: s.Ports, Failure: s.Failure, PendingEvents: len(s.Pending),
		Interrupted: s.Interrupted, InterruptedBy: (*InterruptCauseView)(s.InterruptedBy)}
}

// nodeRunView sets JobID to the ID a job of this node run has (core.NodeRunID);
// for nodes that run no job it simply has no events.
func nodeRunView(r core.NodeRun) NodeRunView {
	v := NodeRunView{Node: r.NodeID, Number: r.Number, Status: string(r.Status), Port: r.Port, Output: r.Output,
		JobID: r.JobID, Worker: r.Worker, Error: r.Error, StartedAt: r.StartedAt}
	if v.JobID == "" {
		v.JobID = core.NodeRunID(r.WorkflowRunID, r.NodeID, r.Number)
	}
	if !r.FinishedAt.IsZero() {
		t := r.FinishedAt
		v.FinishedAt = &t
	}
	return v
}

func mapView(e core.MapExpansion) MapView {
	v := MapView{Node: e.NodeID, Run: e.Run, Items: make([]MapItemView, 0, len(e.Items))}
	for _, it := range e.Items {
		needs := it.Needs
		if needs == nil {
			needs = []string{}
		}
		v.Items = append(v.Items, MapItemView{Key: it.Key, Needs: needs, Group: it.Group, ChildID: it.ChildID,
			Attempt: it.Attempt, Status: string(it.Status), Output: it.Output})
	}
	return v
}

func workflowView(d core.Workflow) WorkflowView {
	v := WorkflowView{Name: d.Name, Hash: d.Hash, Nodes: make([]NodeView, 0, len(d.Nodes)), Edges: []EdgeView{}}
	for _, n := range d.Nodes {
		ports := make([]string, 0, len(n.On))
		for p := range n.On {
			ports = append(ports, p)
		}
		sort.Strings(ports)
		nv := NodeView{ID: n.ID, Type: n.Type, Ports: ports, Budget: n.Budget, Attrs: n.Attrs, Sandbox: n.Sandbox}
		if b, ok := d.Budgets[n.Budget]; ok {
			nv.BudgetMax = b.Max
		}
		v.Nodes = append(v.Nodes, nv)
		for _, p := range ports {
			if n.On[p] == "" {
				continue
			}
			v.Edges = append(v.Edges, EdgeView{From: n.ID, Port: p, To: n.On[p]})
		}
	}
	if len(d.Defaults.On) > 0 {
		v.Defaults = &DefaultsView{On: d.Defaults.On}
	}
	return v
}

func jobEventView(e core.JobEvent) JobEventView {
	data := e.Data
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	return JobEventView{Seq: e.Seq, Kind: e.Kind, Data: data, At: e.At}
}

func workerInfoView(e core.WorkerInfo) WorkerInfoView {
	return WorkerInfoView{ID: e.ID, Version: e.Version, Repos: nonNil(e.Repos), Agents: nonNil(e.Agents),
		Connected: e.Connected, ActiveJobs: e.ActiveJobs, LastSeen: e.LastSeen}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ChatView is a chat in lists and SSE: without the turns' texts.
type ChatView struct {
	ID            string    `json:"id"`
	WorkflowRunID string    `json:"workflow_run_id"`
	Node          string    `json:"node"`
	Number        int       `json:"number"`
	Worker        string    `json:"worker"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Turns         int       `json:"turns"`
	// Status is idle, answering or failed (the last turn).
	Status string `json:"status"`
	// Title is the first message, cut.
	Title string `json:"title"`
}

// ChatTurnView is one turn of a chat.
type ChatTurnView struct {
	JobID      string     `json:"job_id"`
	Number     int        `json:"number"`
	Text       string     `json:"text"`
	Status     string     `json:"status"`
	Reply      string     `json:"reply,omitempty"`
	Error      string     `json:"error,omitempty"`
	At         time.Time  `json:"at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ChatTargetView is a node run a chat can be started on now
// (GET /api/workflow-runs/{id}/chat-targets).
type ChatTargetView struct {
	WorkflowRunID string `json:"workflow_run_id"`
	Node          string `json:"node"`
	Number        int    `json:"number"`
	Subject       string `json:"subject,omitempty"`
}

// ChatDetail is GET /api/chats/{id}.
type ChatDetail struct {
	ChatView
	Repos []string       `json:"repos"`
	Items []ChatTurnView `json:"items"`
	// WorkerConnected: new messages can be sent.
	WorkerConnected bool `json:"worker_connected"`
	// AcceptsFeedback: a step of the workflow waits for chat feedback now.
	AcceptsFeedback bool `json:"accepts_feedback"`
	// WorkflowRunRunning: chats are only on running workflow runs; an ended
	// one's chats are history.
	WorkflowRunRunning bool `json:"workflow_run_running"`
	// MovesTo is the node run the next message moves the chat to: 0 unless
	// the workflow run is running and a newer node run left a snapshot session.
	MovesTo int `json:"moves_to"`
}

func chatSummary(c core.Chat) ChatView {
	v := ChatView{ID: c.ID, WorkflowRunID: c.WorkflowRunID, Node: c.Node, Number: c.Number, Worker: c.Worker, CreatedBy: c.CreatedBy,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Turns: len(c.Turns), Status: "idle"}
	if n := len(c.Turns); n > 0 {
		switch last := c.Turns[n-1]; {
		case last.Status == "":
			v.Status = "answering"
		case last.Status != core.JobOK:
			v.Status = "failed"
		}
		v.Title = c.Turns[0].Text
		if r := []rune(v.Title); len(r) > 80 {
			v.Title = string(r[:80]) + "…"
		}
	}
	return v
}

func chatDetail(c core.Chat, connected, accepts bool) ChatDetail {
	d := ChatDetail{ChatView: chatSummary(c), Repos: c.Workspace.RepoNames(), Items: []ChatTurnView{}, WorkerConnected: connected, AcceptsFeedback: accepts}
	for _, t := range c.Turns {
		tv := ChatTurnView{JobID: t.JobID, Number: t.Number, Text: t.Text, Status: string(t.Status), Reply: t.Reply, Error: t.Error, At: t.At}
		if tv.Status == "" {
			tv.Status = "running"
		}
		if !t.FinishedAt.IsZero() {
			f := t.FinishedAt
			tv.FinishedAt = &f
		}
		d.Items = append(d.Items, tv)
	}
	return d
}
