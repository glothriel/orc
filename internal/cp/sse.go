package cp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// keepAlive is the interval of SSE comment lines that keep idle streams
// (and proxies) open.
const keepAlive = 15 * time.Second

// sseWriter writes server-sent events.
type sseWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func newSSE(w http.ResponseWriter) (*sseWriter, bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// Some browsers (Firefox) hold the stream back until the first body
	// bytes arrive, so write a comment before any event or keep-alive.
	if _, err := w.Write([]byte(": open\n\n")); err != nil {
		return nil, false
	}
	f.Flush()
	return &sseWriter{w: w, f: f}, true
}

func (s *sseWriter) send(msg Message) error {
	data, err := json.Marshal(msg.Data)
	if err != nil {
		return fmt.Errorf("sse data: %w", err)
	}
	var b strings.Builder
	if msg.ID != "" {
		b.WriteString("id: " + msg.ID + "\n")
	}
	b.WriteString("event: " + msg.Event + "\n")
	b.WriteString("data: " + string(data) + "\n\n")
	if _, err := s.w.Write([]byte(b.String())); err != nil {
		return fmt.Errorf("sse write: %w", err)
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) ping() error {
	if _, err := s.w.Write([]byte(": ping\n\n")); err != nil {
		return fmt.Errorf("sse write: %w", err)
	}
	s.f.Flush()
	return nil
}

// pump forwards messages until the client goes away or the subscription
// is dropped; skip filters messages already sent.
func (a *API) pump(r *http.Request, s *sseWriter, ch <-chan Message, skip func(Message) bool) {
	idle := a.d.Clock.After(keepAlive)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-idle:
			// re-arm before writing: once the client sees the ping, the next
			// keep-alive is already scheduled
			idle = a.d.Clock.After(keepAlive)
			if s.ping() != nil {
				return
			}
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if skip != nil && skip(msg) {
				continue
			}
			idle = a.d.Clock.After(keepAlive)
			if s.send(msg) != nil {
				return
			}
		}
	}
}

// streamWorkflowRun streams the projections of a workflow run. Clients open
// the stream first and then load GET /api/workflow-runs/{id}, so no change is
// lost between the two.
func (a *API) streamWorkflowRun(w http.ResponseWriter, r *http.Request) {
	ch, cancel := a.d.Broadcaster.Subscribe(WorkflowRunTopic(r.PathValue("id")))
	defer cancel()
	s, ok := newSSE(w)
	if !ok {
		return
	}
	a.pump(r, s, ch, nil)
}

// streamJob streams job events: the stored ones after ?after= (or the
// Last-Event-ID of a reconnecting EventSource), then live ones.
func (a *API) streamJob(w http.ResponseWriter, r *http.Request) {
	after, ok := afterParam(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	ch, cancel := a.d.Broadcaster.Subscribe(JobEventsTopic(id))
	defer cancel()
	stored, err := a.d.JobEvents.After(r.Context(), id, after)
	if err != nil {
		a.internal(w, "job events", err)
		return
	}
	s, ok := newSSE(w)
	if !ok {
		return
	}
	last := after
	for _, ev := range stored {
		if s.send(Message{Event: EventJob, ID: strconv.FormatInt(ev.Seq, 10), Data: jobEventView(ev)}) != nil {
			return
		}
		last = ev.Seq
	}
	a.pump(r, s, ch, func(m Message) bool {
		seq, err := strconv.ParseInt(m.ID, 10, 64)
		if err != nil || seq <= last {
			return true
		}
		last = seq
		return false
	})
}

// afterParam reads ?after= or the Last-Event-ID header (default 0).
func afterParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	v := r.URL.Query().Get("after")
	if v == "" {
		v = r.Header.Get("Last-Event-ID")
	}
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		writeError(w, http.StatusBadRequest, "after must be a non-negative integer")
		return 0, false
	}
	return n, true
}

// maxStreamTopics is the most topics one GET /api/stream may name.
const maxStreamTopics = 32

// EventStreamMessage is the SSE event name of every message of GET /api/stream.
const EventStreamMessage = "message"

// StreamMessage is the data of an EventStreamMessage: the message of one topic.
type StreamMessage struct {
	Topic string `json:"topic"`
	Event string `json:"event"`
	ID    string `json:"id,omitempty"`
	Data  any    `json:"data"`
}

// streamTopic is one parsed topic of GET /api/stream.
type streamTopic struct {
	name  string // the broadcaster topic
	jobID string // set for job topics
	chats bool   // a chat or chats topic
}

// parseStreamTopic checks a topic against the prefix allowlist.
func parseStreamTopic(t string) (streamTopic, error) {
	if t == ChatsTopic {
		return streamTopic{name: t, chats: true}, nil
	}
	prefix, id, ok := strings.Cut(t, ":")
	if !ok || id == "" {
		return streamTopic{}, fmt.Errorf("malformed topic %q", t)
	}
	switch prefix {
	case "workflow_run":
		return streamTopic{name: t}, nil
	case "job":
		return streamTopic{name: t, jobID: id}, nil
	case "chat":
		return streamTopic{name: t, chats: true}, nil
	}
	return streamTopic{}, fmt.Errorf("unknown topic %q", t)
}

// streamAfter reads the repeated ?after=<job>:<seq> parameters (split at the
// last colon).
func streamAfter(r *http.Request) (map[string]int64, error) {
	out := map[string]int64{}
	for _, v := range r.URL.Query()["after"] {
		i := strings.LastIndex(v, ":")
		if i < 0 {
			return nil, fmt.Errorf("after %q must be <job>:<seq>", v)
		}
		n, err := strconv.ParseInt(v[i+1:], 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("after %q: seq must be a non-negative integer", v)
		}
		out[v[:i]] = n
	}
	return out, nil
}

// streamTopics serves several topics over one SSE connection, as `message`
// events. The topic set is fixed per connection.
func (a *API) streamTopics(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query()["topic"]
	if len(raw) == 0 {
		writeError(w, http.StatusBadRequest, "no topic: pass at least one topic parameter")
		return
	}
	if len(raw) > maxStreamTopics {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("too many topics: %d, at most %d", len(raw), maxStreamTopics))
		return
	}
	after, err := streamAfter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var topics []streamTopic
	seen := map[string]bool{}
	for _, t := range raw {
		p, err := parseStreamTopic(t)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if p.chats && a.d.Chats == nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("topic %q: chats are not served", t))
			return
		}
		if !seen[t] {
			seen[t] = true
			topics = append(topics, p)
		}
	}

	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	out := make(chan Message, subscriberBuffer)
	var wg sync.WaitGroup
	// subscribe every topic before replaying, so no event falls between
	type sub struct {
		t  streamTopic
		ch <-chan Message
	}
	subs := make([]sub, 0, len(topics))
	for _, t := range topics {
		ch, cancel := a.d.Broadcaster.Subscribe(t.name)
		defer cancel()
		subs = append(subs, sub{t, ch})
	}
	emit := func(topic string, m Message) bool {
		select {
		case out <- Message{Event: EventStreamMessage, Data: StreamMessage{Topic: topic, Event: m.Event, ID: m.ID, Data: m.Data}}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	// stored job events, in order, before any live one
	last := map[string]int64{}
	storedBy := map[string][]core.JobEvent{}
	for _, s := range subs {
		if s.t.jobID == "" {
			continue
		}
		last[s.t.name] = after[s.t.jobID]
		stored, err := a.d.JobEvents.After(ctx, s.t.jobID, last[s.t.name])
		if err != nil {
			a.internal(w, "job events", err)
			return
		}
		storedBy[s.t.name] = stored
	}
	sw, ok := newSSE(w)
	if !ok {
		return
	}
	for _, s := range subs {
		for _, ev := range storedBy[s.t.name] {
			m := StreamMessage{Topic: s.t.name, Event: EventJob, ID: strconv.FormatInt(ev.Seq, 10), Data: jobEventView(ev)}
			if sw.send(Message{Event: EventStreamMessage, Data: m}) != nil {
				return
			}
			last[s.t.name] = ev.Seq
		}
	}
	for _, s := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seqFloor, isJob := last[s.t.name]
			for {
				select {
				case <-ctx.Done():
					return
				case m, ok := <-s.ch:
					if !ok {
						stop() // the subscriber lagged: end the stream
						return
					}
					if isJob {
						seq, err := strconv.ParseInt(m.ID, 10, 64)
						if err != nil || seq <= seqFloor {
							continue
						}
						seqFloor = seq
					}
					if !emit(s.t.name, m) {
						return
					}
				}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	a.pump(r.WithContext(ctx), sw, out, nil)
}
