package wftest

import (
	"fmt"

	"orc/internal/core"
)

// Fake is one fake of a Spec: NodeFake, JobFake or EmitRule.
type Fake interface{ isFake() }

// Call is what a fake received: a node run (node fakes) or an evaluated job
// (job fakes, Kind set).
type Call struct {
	Node   string
	Number int
	// Type is the node type.
	Type string
	// Kind is the job kind; empty for a node fake.
	Kind string
	// Params are the attributes of the node (rendered when they can be) or
	// the params of the job.
	Params  map[string]any
	Input   map[string]any
	Vars    map[string]any
	Outputs map[string]map[string]any
}

// NodeResult is the answer of a node fake.
type NodeResult struct {
	Port   string
	Output map[string]any
	Vars   map[string]any
	// Emit lists events published through the router after the node run.
	Emit []core.Event
	// Fail, when set, makes the node run fail with this message.
	Fail string
}

// NodeBehavior answers one node run.
type NodeBehavior func(Call) NodeResult

// JobResult is the answer of a job fake.
type JobResult struct {
	Status core.JobStatus
	Port   string
	Output map[string]any
	Error  string
}

// JobBehavior answers one job.
type JobBehavior func(Call) JobResult

// NodeFake replaces Execute of the node with the ID Node, or of all nodes of
// the type Type (the ID wins). Ports and Validate stay the real ones.
type NodeFake struct {
	Node, Type string
	Behavior   NodeBehavior
}

// JobFake makes the real node run against a fake job dispatcher.
type JobFake struct {
	Node, Type string
	Behavior   JobBehavior
}

// EmitRule publishes Event through the router: After "<node>#<n>" when that
// node run ends, WhenWaiting "<node>#<n>" when that wait node run subscribed.
type EmitRule struct {
	Event       core.Event
	After       string
	WhenWaiting string
}

func (NodeFake) isFake() {}
func (JobFake) isFake()  {}
func (EmitRule) isFake() {}

// NodeLiteral always answers r.
func NodeLiteral(r NodeResult) NodeBehavior { return func(Call) NodeResult { return r } }

// NodeSequence answers by node run number: entry number-1, the last repeats.
func NodeSequence(rs ...NodeResult) NodeBehavior {
	return func(c Call) NodeResult {
		if len(rs) == 0 {
			return NodeResult{}
		}
		return rs[min(c.Number, len(rs))-1]
	}
}

// JobLiteral always answers r.
func JobLiteral(r JobResult) JobBehavior { return func(Call) JobResult { return r } }

// JobSequence answers by node run number: entry number-1, the last repeats.
func JobSequence(rs ...JobResult) JobBehavior {
	return func(c Call) JobResult {
		if len(rs) == 0 {
			return JobResult{}
		}
		return rs[min(c.Number, len(rs))-1]
	}
}

// ref parses "<node>#<n>".
func parseRef(s string) (node string, number int, err error) {
	var n int
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '#' {
			if _, err := fmt.Sscanf(s[i+1:], "%d", &n); err != nil || n < 1 || i == 0 {
				break
			}
			return s[:i], n, nil
		}
	}
	return "", 0, fmt.Errorf("node run %q: want <node>#<n>", s)
}

type nodeRef struct {
	node   string
	number int
}
