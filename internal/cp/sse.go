package cp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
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
