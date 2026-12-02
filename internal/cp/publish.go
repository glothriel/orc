package cp

import (
	"context"
	"log/slog"
	"strconv"

	"orc/internal/core"
)

// SSE event names of the instance stream and the job stream.
const (
	EventNodeRun  = "node_run"
	EventState    = "state"
	EventMap      = "map"
	EventInstance = "instance"
	EventJob      = "job_event"
	// EventChat is a chat change (instance stream, chats stream).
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

// Instances decorates an instance writer: state publishes event state;
// Create and Finish re-read the instance from r and publish event
// instance (a failed read is logged and nothing is published).
func (p *Publishing) Instances(w core.InstanceWriter, r core.InstanceReader) core.InstanceWriter {
	return &publishingInstances{inner: w, reader: r, b: p.b, logger: p.logger}
}

type publishingNodeRuns struct {
	inner core.NodeRunStore
	b     Broadcaster
}

func (s *publishingNodeRuns) Upsert(ctx context.Context, run core.NodeRun) error {
	if err := s.inner.Upsert(ctx, run); err != nil {
		return err
	}
	s.b.Publish(InstanceTopic(run.InstanceID), Message{Event: EventNodeRun, Data: nodeRunView(run)})
	return nil
}

func (s *publishingNodeRuns) List(ctx context.Context, instanceID string) ([]core.NodeRun, error) {
	return s.inner.List(ctx, instanceID)
}

type publishingMaps struct {
	inner core.MapStore
	b     Broadcaster
}

func (s *publishingMaps) Upsert(ctx context.Context, exp core.MapExpansion) error {
	if err := s.inner.Upsert(ctx, exp); err != nil {
		return err
	}
	s.b.Publish(InstanceTopic(exp.InstanceID), Message{Event: EventMap, Data: mapView(exp)})
	return nil
}

func (s *publishingMaps) Get(ctx context.Context, instanceID, nodeID string) (core.MapExpansion, error) {
	return s.inner.Get(ctx, instanceID, nodeID)
}

func (s *publishingMaps) List(ctx context.Context, instanceID string) ([]core.MapExpansion, error) {
	return s.inner.List(ctx, instanceID)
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

type publishingInstances struct {
	inner  core.InstanceWriter
	reader core.InstanceReader
	b      Broadcaster
	logger *slog.Logger
}

func (s *publishingInstances) Create(ctx context.Context, inst core.Instance) error {
	if err := s.inner.Create(ctx, inst); err != nil {
		return err
	}
	s.publishInstance(ctx, inst.ID)
	return nil
}

func (s *publishingInstances) SaveState(ctx context.Context, st core.InstanceState) error {
	if err := s.inner.SaveState(ctx, st); err != nil {
		return err
	}
	s.b.Publish(InstanceTopic(st.InstanceID), Message{Event: EventState, Data: stateView(st)})
	return nil
}

func (s *publishingInstances) Finish(ctx context.Context, id string, end core.InstanceEnd) error {
	if err := s.inner.Finish(ctx, id, end); err != nil {
		return err
	}
	s.publishInstance(ctx, id)
	return nil
}

func (s *publishingInstances) publishInstance(ctx context.Context, id string) {
	inst, err := s.reader.Get(ctx, id)
	if err != nil {
		s.logger.Warn("publish instance", "instance", id, "err", err)
		return
	}
	s.b.Publish(InstanceTopic(id), Message{Event: EventInstance, Data: instanceView(inst)})
}
