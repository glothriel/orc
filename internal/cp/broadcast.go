package cp

import "sync"

// Message is one change published on a topic; SSE sends Event as the
// event name, ID as the event id (optional) and Data as JSON.
type Message struct {
	Event string
	ID    string
	Data  any
}

// Broadcaster fans out live changes to SSE streams. Publish never blocks.
type Broadcaster interface {
	Publish(topic string, msg Message)
	// Subscribe returns a channel of the topic's messages and a cancel
	// function. The channel is closed by cancel or when the subscriber
	// falls behind (the client then reconnects and reloads).
	Subscribe(topic string) (<-chan Message, func())
}

// WorkflowRunTopic is the topic of a workflow run's projections (node_run,
// state, map, workflow run).
func WorkflowRunTopic(workflowRunID string) string { return "workflow_run:" + workflowRunID }

// JobEventsTopic is the topic of a job's progress events.
func JobEventsTopic(jobID string) string { return "job:" + jobID }

// subscriberBuffer is the number of messages a subscriber may lag behind.
const subscriberBuffer = 256

type subscriber struct {
	ch     chan Message
	closed bool
}

// Hub is the in-memory Broadcaster.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[*subscriber]struct{}
}

var _ Broadcaster = (*Hub)(nil)

// NewHub returns an empty hub.
func NewHub() *Hub {
	return &Hub{subs: map[string]map[*subscriber]struct{}{}}
}

// Publish delivers msg to every subscriber of topic; a subscriber whose
// buffer is full is dropped (its channel is closed).
func (h *Hub) Publish(topic string, msg Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[topic] {
		select {
		case s.ch <- msg:
		default:
			h.removeLocked(topic, s)
		}
	}
}

// Subscribe registers a subscriber of topic.
func (h *Hub) Subscribe(topic string) (<-chan Message, func()) {
	s := &subscriber{ch: make(chan Message, subscriberBuffer)}
	h.mu.Lock()
	if h.subs[topic] == nil {
		h.subs[topic] = map[*subscriber]struct{}{}
	}
	h.subs[topic][s] = struct{}{}
	h.mu.Unlock()
	return s.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.removeLocked(topic, s)
	}
}

func (h *Hub) removeLocked(topic string, s *subscriber) {
	if s.closed {
		return
	}
	s.closed = true
	close(s.ch)
	delete(h.subs[topic], s)
	if len(h.subs[topic]) == 0 {
		delete(h.subs, topic)
	}
}
