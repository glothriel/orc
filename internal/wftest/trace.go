package wftest

import (
	"context"
	"sort"
	"sync"

	"orc/internal/core"
)

// orderedNodeRuns is a core.NodeRunStore that lists node runs in the order
// they were first stored: the fake clock does not move, so the start times of
// the store cannot order them.
type orderedNodeRuns struct {
	core.NodeRunStore
	mu  sync.Mutex
	seq map[string]int
}

func newOrderedNodeRuns(inner core.NodeRunStore) *orderedNodeRuns {
	return &orderedNodeRuns{NodeRunStore: inner, seq: map[string]int{}}
}

func (o *orderedNodeRuns) Upsert(ctx context.Context, run core.NodeRun) error {
	o.mu.Lock()
	id := core.NodeRunID(run.WorkflowRunID, run.NodeID, run.Number)
	if _, ok := o.seq[id]; !ok {
		o.seq[id] = len(o.seq)
	}
	o.mu.Unlock()
	return o.NodeRunStore.Upsert(ctx, run)
}

func (o *orderedNodeRuns) List(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	list, err := o.NodeRunStore.List(ctx, workflowRunID)
	if err != nil {
		return nil, err //nolint:wrapcheck // a store error as it is
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	sort.SliceStable(list, func(i, j int) bool {
		a, aok := o.seq[core.NodeRunID(list[i].WorkflowRunID, list[i].NodeID, list[i].Number)]
		b, bok := o.seq[core.NodeRunID(list[j].WorkflowRunID, list[j].NodeID, list[j].Number)]
		if aok != bok {
			return aok
		}
		return a < b
	})
	return list, nil
}

// trace is what the fakes of one session record.
type trace struct {
	mu       sync.Mutex
	calls    map[string][]Call
	params   map[string]map[string]any
	emitted  []core.Event
	problems []string
}

func newTrace() *trace {
	return &trace{calls: map[string][]Call{}, params: map[string]map[string]any{}}
}

func (t *trace) call(c Call) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls[c.Node] = append(t.calls[c.Node], c)
}

func (t *trace) emit(ev core.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.emitted = append(t.emitted, ev)
}

func (t *trace) problem(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.problems = append(t.problems, msg)
}

// nodeParams records the params of a node run, by node run ID.
func (t *trace) nodeParams(id string, params map[string]any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.params[id] = params
}
