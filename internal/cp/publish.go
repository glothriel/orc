package cp

import (
	"context"
	"log/slog"
	"strconv"

	"orc/internal/core"
)

// SSE event names of the workflow run stream and the job stream.
const (
	EventNodeRun     = "node_run"
	EventState       = "state"
	EventMap         = "map"
	EventWorkflowRun = "workflow_run"
	EventJob         = "job_event"
	// EventChat is a chat change (workflow run stream, chats stream).
	EventChat = "chat"
)

// Publishing wraps projection stores: after a successful write it
// publishes the change in the Broadcaster. The engine does not know
// about the UI.
type Publishing struct {
	b      Broadcaster
	logger *slog.Logger
}

// NewPublishing returns the decorator factory.
func NewPublishing(b Broadcaster, logger *slog.Logger) *Publishing {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Publishing{b: b, logger: logger}
}

// NodeRuns decorates a node run store (event node_run).
func (p *Publishing) NodeRuns(inner core.NodeRunStore) core.NodeRunStore {
	return &publishingNodeRuns{inner: inner, b: p.b}
}

// Maps decorates a map store (event map).
func (p *Publishing) Maps(inner core.MapStore) core.MapStore {
	return &publishingMaps{inner: inner, b: p.b}
}

// JobEvents decorates a job event store (event job_event, id = seq).
func (p *Publishing) JobEvents(inner core.JobEventStore) core.JobEventStore {
	return &publishingJobEvents{inner: inner, b: p.b}
}

// WorkflowRuns decorates a workflow run writer: state publishes event state;
// Create and Finish re-read the workflow run from r and publish event
// workflow run (a failed read is logged and nothing is published).
func (p *Publishing) WorkflowRuns(w core.WorkflowRunWriter, r core.WorkflowRunReader) core.WorkflowRunWriter {
	return &publishingWorkflowRuns{inner: w, reader: r, b: p.b, logger: p.logger}
}

type publishingNodeRuns struct {
	inner core.NodeRunStore
	b     Broadcaster
}

func (s *publishingNodeRuns) Upsert(ctx context.Context, run core.NodeRun) error {
	if err := s.inner.Upsert(ctx, run); err != nil {
		return err
	}
	s.b.Publish(WorkflowRunTopic(run.WorkflowRunID), Message{Event: EventNodeRun, Data: nodeRunView(run)})
	return nil
}

func (s *publishingNodeRuns) List(ctx context.Context, workflowRunID string) ([]core.NodeRun, error) {
	return s.inner.List(ctx, workflowRunID)
}

type publishingMaps struct {
	inner core.MapStore
	b     Broadcaster
}

func (s *publishingMaps) Upsert(ctx context.Context, exp core.MapExpansion) error {
	if err := s.inner.Upsert(ctx, exp); err != nil {
		return err
	}
	s.b.Publish(WorkflowRunTopic(exp.WorkflowRunID), Message{Event: EventMap, Data: mapView(exp)})
	return nil
}

func (s *publishingMaps) Get(ctx context.Context, workflowRunID, nodeID string) (core.MapExpansion, error) {
	return s.inner.Get(ctx, workflowRunID, nodeID)
}

func (s *publishingMaps) List(ctx context.Context, workflowRunID string) ([]core.MapExpansion, error) {
	return s.inner.List(ctx, workflowRunID)
}

type publishingJobEvents struct {
	inner core.JobEventStore
	b     Broadcaster
}

func (s *publishingJobEvents) Append(ctx context.Context, ev core.JobEvent) error {
	if err := s.inner.Append(ctx, ev); err != nil {
		return err
	}
	s.b.Publish(JobEventsTopic(ev.JobID), Message{Event: EventJob, ID: strconv.FormatInt(ev.Seq, 10), Data: jobEventView(ev)})
	return nil
}

func (s *publishingJobEvents) After(ctx context.Context, jobID string, after int64) ([]core.JobEvent, error) {
	return s.inner.After(ctx, jobID, after)
}

type publishingWorkflowRuns struct {
	inner  core.WorkflowRunWriter
	reader core.WorkflowRunReader
	b      Broadcaster
	logger *slog.Logger
}

func (s *publishingWorkflowRuns) Create(ctx context.Context, inst core.WorkflowRun) error {
	if err := s.inner.Create(ctx, inst); err != nil {
		return err
	}
	s.publishWorkflowRun(ctx, inst.ID)
	return nil
}

func (s *publishingWorkflowRuns) SaveState(ctx context.Context, st core.WorkflowRunState) error {
	if err := s.inner.SaveState(ctx, st); err != nil {
		return err
	}
	s.b.Publish(WorkflowRunTopic(st.WorkflowRunID), Message{Event: EventState, Data: stateView(st)})
	return nil
}

func (s *publishingWorkflowRuns) Finish(ctx context.Context, id string, end core.WorkflowRunEnd) error {
	if err := s.inner.Finish(ctx, id, end); err != nil {
		return err
	}
	s.publishWorkflowRun(ctx, id)
	return nil
}

func (s *publishingWorkflowRuns) publishWorkflowRun(ctx context.Context, id string) {
	inst, err := s.reader.Get(ctx, id)
	if err != nil {
		s.logger.Warn("publish workflow run", "workflow_run", id, "err", err)
		return
	}
	s.b.Publish(WorkflowRunTopic(id), Message{Event: EventWorkflowRun, Data: workflowRunView(inst)})
}
