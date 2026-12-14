package wftest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"orc/internal/core"
)

// NodeRunResult is one node run of a workflow run.
type NodeRunResult struct {
	Node   string
	Number int
	Status core.NodeRunStatus
	Port   string
	Output map[string]any
	Error  string
	Params map[string]any
}

// RunResult is one workflow run: the root one or a child workflow run.
type RunResult struct {
	ID       string
	Workflow string
	// Status is success, failed, or running for a run that did not finish.
	Status  core.WorkflowRunStatus
	Failure *core.Failure
	// Error is the error the workflow run ended with.
	Error    string
	Output   map[string]any
	Vars     map[string]any
	NodeRuns []NodeRunResult
}

// Stalled says where a workflow run that did not finish waits.
type Stalled struct {
	WorkflowRun string
	Node        string
	Number      int
	// Events are the event types the node run waits for.
	Events []string
}

// Result is the state of a session at an idle point.
type Result struct {
	RunResult
	// Children are the child workflow runs, in start order.
	Children []RunResult
	// Stalled is set when the workflow run did not finish and nothing is left
	// to run.
	Stalled *Stalled
	// StepLimit names the node the workflow run reached the step limit at.
	StepLimit string
	// Emitted are the events published (start events, emit and after rules,
	// Session.Emit), in order.
	Emitted []core.Event
	// Calls are what the fakes received, per node.
	Calls map[string][]Call
	// Problems are failures of the test itself: a node without a fake, a fake
	// taking a port the node does not have, the step limit.
	Problems []string
}

// Err joins the problems, nil when there are none.
func (r Result) Err() error {
	if len(r.Problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(r.Problems, "; "))
}

// Result reads the state of the session.
func (s *Session) Result() (Result, error) {
	ctx := context.Background()
	ids, err := s.workflowRuns(ctx)
	if err != nil {
		return Result{}, err
	}
	var res Result
	for i, id := range ids {
		rr, err := s.runResult(ctx, id)
		if err != nil {
			return Result{}, err
		}
		if i == 0 {
			res.RunResult = rr
			continue
		}
		res.Children = append(res.Children, rr)
	}
	s.trace.mu.Lock()
	res.Emitted = slices.Clone(s.trace.emitted)
	res.Calls = map[string][]Call{}
	for k, v := range s.trace.calls {
		res.Calls[k] = slices.Clone(v)
	}
	res.Problems = slices.Clone(s.trace.problems)
	s.trace.mu.Unlock()
	if res.Status == core.WorkflowRunRunning {
		if res.Stalled, err = s.stalled(ctx, ids); err != nil {
			return Result{}, err
		}
	}
	if strings.Contains(res.Error, core.ErrStepLimit.Error()) {
		st, err := s.env.Runs.State(ctx, s.runID)
		if err != nil {
			return Result{}, fmt.Errorf("state: %w", err)
		}
		res.StepLimit = st.Node
		res.Problems = append(res.Problems, fmt.Sprintf("step limit reached at node %s: %s", st.Node, res.Error))
	}
	return res, nil
}

func (s *Session) runResult(ctx context.Context, id string) (RunResult, error) {
	run, err := s.env.Runs.Get(ctx, id)
	if err != nil {
		return RunResult{}, fmt.Errorf("workflow run %s: %w", id, err)
	}
	st, err := s.env.Runs.State(ctx, id)
	if err != nil {
		return RunResult{}, fmt.Errorf("workflow run %s state: %w", id, err)
	}
	rr := RunResult{
		ID: id, Workflow: run.WorkflowName, Status: run.Status, Failure: st.Failure, Error: run.Error,
		Output: run.Output, Vars: st.Vars,
	}
	list, err := s.nodeRuns.List(ctx, id)
	if err != nil {
		return RunResult{}, fmt.Errorf("workflow run %s node runs: %w", id, err)
	}
	s.trace.mu.Lock()
	defer s.trace.mu.Unlock()
	for _, nr := range list {
		rr.NodeRuns = append(rr.NodeRuns, NodeRunResult{
			Node: nr.NodeID, Number: nr.Number, Status: nr.Status, Port: nr.Port, Output: nr.Output, Error: nr.Error,
			Params: s.trace.params[core.NodeRunID(id, nr.NodeID, nr.Number)],
		})
	}
	return rr, nil
}

// stalled finds the last open node run of the workflow runs still running.
func (s *Session) stalled(ctx context.Context, ids []string) (*Stalled, error) {
	var out *Stalled
	for _, id := range ids {
		run, err := s.env.Runs.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("workflow run %s: %w", id, err)
		}
		if run.Status != core.WorkflowRunRunning {
			continue
		}
		list, err := s.nodeRuns.List(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("workflow run %s node runs: %w", id, err)
		}
		for _, nr := range list {
			if isOpen(nr.Status) {
				out = &Stalled{WorkflowRun: id, Node: nr.NodeID, Number: nr.Number}
			}
		}
	}
	if out == nil {
		return &Stalled{}, nil
	}
	subs, err := s.env.Subs.ForWorkflowRun(ctx, out.WorkflowRun)
	if err != nil {
		return nil, fmt.Errorf("subscriptions: %w", err)
	}
	for _, sub := range subs {
		if sub.ID != core.NodeRunID(out.WorkflowRun, out.Node, out.Number) {
			continue
		}
		for _, f := range sub.Events {
			out.Events = append(out.Events, f.Type)
		}
	}
	return out, nil
}
