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
	Definition string `json:"definition"`
	Hash       string `json:"definition_hash"`
	Archived   bool   `json:"archived,omitempty"`
	ParentID   string `json:"parent_id,omitempty"`
	ParentNode string `json:"parent_node,omitempty"`
	Key        string `json:"key,omitempty"`
	Subject    string `json:"subject"`
	// Title is the definition's title template rendered with the input;
	// empty when the definition has none.
	Title     string         `json:"title,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	Status    string         `json:"status"`
	Output    map[string]any `json:"output,omitempty"`
	Error     string         `json:"error,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	// Attention is nil for a workflow run without state.
	Attention *AttentionView `json:"attention,omitempty"`
	// Links point to external systems (the subject).
	Links []core.Link `json:"links,omitempty"`
	// Tree mode only (GET /api/workflow-runs?tree=1): the map descendants, the
	// descendants per attention state and whether the row matches the filter.
	Children []WorkflowRunView `json:"children,omitempty"`
	Counts   map[string]int    `json:"counts,omitempty"`
	Matches  *bool             `json:"matches,omitempty"`
}

// StateView is the interpreter state of a workflow run.
type StateView struct {
	Node    string                    `json:"node"`
	Steps   int                       `json:"steps"`
	Visits  map[string]int            `json:"visits"`
	Budgets map[string]int            `json:"budgets"`
	Vars    map[string]any            `json:"vars"`
	Outputs map[string]map[string]any `json:"outputs"`
	Ports   map[string]string         `json:"ports"`
	Event   *core.Event               `json:"event"`
	Failure *core.Failure             `json:"failure"`
	// PendingEvents counts events a wait received but did not take, kept
	// for the next waits (WorkflowRunState.Pending).
	PendingEvents int `json:"pending_events"`
	// Interrupted: the workflow run took an interrupt and follows its
	// interrupted route.
	Interrupted bool `json:"interrupted"`
}

// NodeRunView is one visit of a node.
type NodeRunView struct {
	Node   string         `json:"node"`
	Visit  int            `json:"visit"`
	Status string         `json:"status"`
	Port   string         `json:"port,omitempty"`
	Output map[string]any `json:"output,omitempty"`
	JobID  string         `json:"job_id,omitempty"`
	Edge   string         `json:"edge,omitempty"`
	Error  string         `json:"error,omitempty"`
	// Waiting says why the running node's job is not assigned to an edge yet.
	Waiting    string     `json:"waiting,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Links come from the outputs the node type declares as links.
	Links []core.Link `json:"links,omitempty"`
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

// DefinitionView is the graph of a definition: nodes with ports and the
// edges between them.
type DefinitionView struct {
	Name  string     `json:"name"`
	Hash  string     `json:"hash"`
	Nodes []NodeView `json:"nodes"`
	Edges []EdgeView `json:"edges"`
}

// NodeView is a node of the graph.
type NodeView struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Ports     []string       `json:"ports"`
	Budget    string         `json:"budget,omitempty"`
	BudgetMax int            `json:"budget_max,omitempty"`
	Attrs     map[string]any `json:"attrs,omitempty"`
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
	Definition  DefinitionView  `json:"definition"`
	NodeRuns    []NodeRunView   `json:"node_runs"`
	Maps        []MapView       `json:"maps"`
}

// JobEventView is one job progress event.
type JobEventView struct {
	Seq  int64           `json:"seq"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

// EdgeInfoView is a row of GET /api/edges.
type EdgeInfoView struct {
	ID         string    `json:"id"`
	Version    string    `json:"version"`
	Repos      []string  `json:"repos"`
	Runners    []string  `json:"runners"`
	Connected  bool      `json:"connected"`
	ActiveJobs int       `json:"active_jobs"`
	LastSeen   time.Time `json:"last_seen"`
}

func workflowRunView(i core.WorkflowRun) WorkflowRunView {
	return WorkflowRunView{ID: i.ID, Definition: i.DefinitionName, Hash: i.DefinitionHash, ParentID: i.ParentID, ParentNode: i.ParentNode,
		Key: i.Key, Archived: i.Archived, Subject: i.Subject, Input: i.Input, Status: string(i.Status), Output: i.Output, Error: i.Error,
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt}
}

func stateView(s core.WorkflowRunState) StateView {
	return StateView{Node: s.Node, Steps: s.Steps, Visits: s.Visits, Budgets: s.Budgets, Vars: s.Vars,
		Outputs: s.Outputs, Ports: s.Ports, Event: s.Event, Failure: s.Failure, PendingEvents: len(s.Pending),
		Interrupted: s.Interrupted}
}

// nodeRunView sets JobID to the ID a job of this visit has (core.VisitID);
// for nodes that run no job it simply has no events.
func nodeRunView(r core.NodeRun) NodeRunView {
	v := NodeRunView{Node: r.NodeID, Visit: r.Visit, Status: string(r.Status), Port: r.Port, Output: r.Output,
		JobID: r.JobID, Edge: r.Edge, Error: r.Error, StartedAt: r.StartedAt}
	if v.JobID == "" {
		v.JobID = core.VisitID(r.WorkflowRunID, r.NodeID, r.Visit)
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

func definitionView(d core.Definition) DefinitionView {
	v := DefinitionView{Name: d.Name, Hash: d.Hash, Nodes: make([]NodeView, 0, len(d.Nodes)), Edges: []EdgeView{}}
	for _, n := range d.Nodes {
		ports := make([]string, 0, len(n.On))
		for p := range n.On {
			ports = append(ports, p)
		}
		sort.Strings(ports)
		nv := NodeView{ID: n.ID, Type: n.Type, Ports: ports, Budget: n.Budget, Attrs: n.Attrs}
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
	return v
}

func jobEventView(e core.JobEvent) JobEventView {
	data := e.Data
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	return JobEventView{Seq: e.Seq, Kind: e.Kind, Data: data, At: e.At}
}

func edgeInfoView(e core.EdgeInfo) EdgeInfoView {
	return EdgeInfoView{ID: e.ID, Version: e.Version, Repos: nonNil(e.Repos), Runners: nonNil(e.Runners),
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
	Visit         int       `json:"visit"`
	Edge          string    `json:"edge"`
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
	Text       string     `json:"text"`
	Status     string     `json:"status"`
	Reply      string     `json:"reply,omitempty"`
	Error      string     `json:"error,omitempty"`
	At         time.Time  `json:"at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ChatDetail is GET /api/chats/{id}.
type ChatDetail struct {
	ChatView
	Repos []string       `json:"repos"`
	Items []ChatTurnView `json:"items"`
	// EdgeConnected: new messages can be sent.
	EdgeConnected bool `json:"edge_connected"`
	// AcceptsFeedback: a step of the workflow waits for chat feedback now.
	AcceptsFeedback bool `json:"accepts_feedback"`
	// WorkflowRunRunning: chats are only on running workflow runs; an ended
	// one's chats are history.
	WorkflowRunRunning bool `json:"workflow_run_running"`
}

func chatSummary(c core.Chat) ChatView {
	v := ChatView{ID: c.ID, WorkflowRunID: c.WorkflowRunID, Node: c.Node, Visit: c.Visit, Edge: c.Edge, CreatedBy: c.CreatedBy,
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
	d := ChatDetail{ChatView: chatSummary(c), Repos: c.Workspace.RepoNames(), Items: []ChatTurnView{}, EdgeConnected: connected, AcceptsFeedback: accepts}
	for _, t := range c.Turns {
		tv := ChatTurnView{JobID: t.JobID, Text: t.Text, Status: string(t.Status), Reply: t.Reply, Error: t.Error, At: t.At}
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
