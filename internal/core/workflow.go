package core

import "fmt"

// Workflow is a parsed and validated workflow together with its prompts,
// schemas and JS library. It is immutable and identified by Hash.
type Workflow struct {
	Name    string
	Hash    string
	Version int
	Trigger *Trigger
	// Interrupt lists the events that interrupt a running workflow run of
	// this workflow with the event's subject; empty when there is none.
	Interrupt []EventFilter
	// Title is a template of the workflow run title, rendered with the input
	// when the API serves a workflow run; "" when the workflow has none.
	Title string
	Input map[string]any
	Vars  map[string]any
	// Labels are the labels a repository must have for the workflow to work.
	Labels    []string
	Budgets   map[string]Budget
	Defaults  Defaults
	Workspace map[string]any
	Output    map[string]any
	// Nodes keeps workflow order; the first node is the start node.
	Nodes []NodeSpec
	// Files maps a path relative to the workflows dir (prompts/x.md,
	// schemas/x.json, lib/x.js) to its content.
	Files map[string]string
	// Projects maps a Jira project key to its allowed repositories.
	Projects map[string][]string
}

// Trigger starts a workflow on a domain event.
type Trigger struct {
	On    string
	Match map[string]any
}

// Budget limits how many times nodes using it may execute.
type Budget struct {
	Max     int
	ResetOn []string
}

// Defaults holds workflow-wide defaults.
type Defaults struct {
	On map[string]string
}

// NodeSpec is one node of a workflow. Common attributes are typed
// fields; type-specific attributes stay in Attrs and are interpreted by
// the node type.
type NodeSpec struct {
	ID        string
	Type      string
	On        map[string]string
	Budget    string
	Set       map[string]any
	Workspace map[string]any
	Attrs     map[string]any
	// Line is the line of the node id; Lines maps attribute name -> line.
	Line  int
	Lines map[string]int
}

// Problem is one static validation finding.
type Problem struct {
	File    string
	Line    int
	Message string
}

// String formats the problem as file:line: message.
func (p Problem) String() string {
	return fmt.Sprintf("%s:%d: %s", p.File, p.Line, p.Message)
}
