package core

import (
	"fmt"
	"regexp"
)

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
	Labels []string
	// Skills are the names of skills from the skill pool every agent node of
	// the workflow gets.
	Skills    []string
	Budgets   map[string]Budget
	Defaults  Defaults
	Workspace map[string]any
	// Sandbox holds the sandbox settings (image, access); nil when none.
	Sandbox map[string]any
	Output  map[string]any
	// Nodes keeps workflow order; the first node is the start node.
	Nodes []NodeSpec
	// Files maps a path relative to the workflows dir (prompts/x.md,
	// schemas/x.json, lib/x.js) to its content.
	Files map[string]string
}

// Trigger starts a workflow on a domain event.
type Trigger struct {
	On    string
	Match map[string]any
	// Lock is the template of the lock key: at most one active workflow run
	// per workflow and key. Empty: the subject is the lock.
	Lock     string
	Cron     string
	Timezone string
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
	// Sandbox holds the sandbox settings (image, access); nil when none. A
	// non-mapping value (map's own|parent) stays in Attrs.
	Sandbox map[string]any
	Attrs   map[string]any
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

// DefaultImage is the reserved name of the worker's default sandbox image.
const DefaultImage = "default"

var imageNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// The concurrency pools every worker has.
const (
	PoolHeavy = "heavy"
	PoolLight = "light"
)

var poolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

// ValidPoolName reports whether s is a concurrency pool name.
func ValidPoolName(s string) bool { return poolNameRe.MatchString(s) }

// ValidImageName reports whether s is a sandbox image name.
func ValidImageName(s string) bool { return imageNameRe.MatchString(s) }
