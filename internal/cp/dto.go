package cp

import (
	"encoding/json"
	"sort"
	"time"

	"orc/internal/core"
)

// JSON views of the read API and of the SSE messages. Core types carry no
// JSON tags; the API owns its wire format.

// InstanceView is an instance in the API.
type InstanceView struct {
	ID         string         `json:"id"`
	Definition string         `json:"definition"`
	Hash       string         `json:"definition_hash"`
	ParentID   string         `json:"parent_id,omitempty"`
	ParentNode string         `json:"parent_node,omitempty"`
	Key        string         `json:"key,omitempty"`
	Subject    string         `json:"subject"`
	Input      map[string]any `json:"input,omitempty"`
	Status     string         `json:"status"`
	Output     map[string]any `json:"output,omitempty"`
	Error      string         `json:"error,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	// Node is the current node (list only).
	Node string `json:"node,omitempty"`
}

// StateView is the interpreter state of an instance.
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
}

// NodeRunView is one visit of a node.
type NodeRunView struct {
	Node       string         `json:"node"`
	Visit      int            `json:"visit"`
	Status     string         `json:"status"`
	Port       string         `json:"port,omitempty"`
	Output     map[string]any `json:"output,omitempty"`
	JobID      string         `json:"job_id,omitempty"`
	Edge       string         `json:"edge,omitempty"`
	Error      string         `json:"error,omitempty"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at,omitempty"`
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

// InstanceDetail is GET /api/instances/{id}.
type InstanceDetail struct {
	Instance   InstanceView   `json:"instance"`
	State      *StateView     `json:"state"`
	Definition DefinitionView `json:"definition"`
	NodeRuns   []NodeRunView  `json:"node_runs"`
	Maps       []MapView      `json:"maps"`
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

func instanceView(i core.Instance) InstanceView {
	return InstanceView{ID: i.ID, Definition: i.DefinitionName, Hash: i.DefinitionHash, ParentID: i.ParentID, ParentNode: i.ParentNode,
		Key: i.Key, Subject: i.Subject, Input: i.Input, Status: string(i.Status), Output: i.Output, Error: i.Error,
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt}
}

func stateView(s core.InstanceState) StateView {
	return StateView{Node: s.Node, Steps: s.Steps, Visits: s.Visits, Budgets: s.Budgets, Vars: s.Vars,
		Outputs: s.Outputs, Ports: s.Ports, Event: s.Event, Failure: s.Failure}
}

// nodeRunView sets JobID to the ID a job of this visit has (core.JobID);
// for nodes that run no job it simply has no events.
func nodeRunView(r core.NodeRun) NodeRunView {
	v := NodeRunView{Node: r.NodeID, Visit: r.Visit, Status: string(r.Status), Port: r.Port, Output: r.Output,
		JobID: r.JobID, Edge: r.Edge, Error: r.Error, StartedAt: r.StartedAt}
	if v.JobID == "" {
		v.JobID = core.JobID(r.InstanceID, r.NodeID, r.Visit)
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
