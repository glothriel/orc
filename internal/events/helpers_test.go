package events_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test constant

// fakeSource is a source of "test" entities whose state is a label set.
// Webhook deliveries carry the entity ID as body and the secret in
// X-Secret.
type fakeSource struct {
	mu      sync.Mutex
	labels  map[string][]string
	clock   core.Clock
	fetches int
	changed []string
}

func newFakeSource(clock core.Clock) *fakeSource {
	return &fakeSource{labels: map[string][]string{}, clock: clock}
}

func (s *fakeSource) set(id string, labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labels[id] = labels
	s.changed = append(s.changed, id)
}

func ref(id string) core.EntityRef { return core.EntityRef{Source: "test", Kind: "item", ID: id} }

func (s *fakeSource) Changed(_ context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var refs []core.EntityRef
	for _, id := range s.changed {
		refs = append(refs, ref(id))
	}
	s.changed = nil
	return refs, core.PollCursor{Name: since.Name, At: s.clock.Now().Add(-2 * time.Minute)}, nil
}

// Subscribed returns the items that filters name in the match "item".
func (s *fakeSource) Subscribed(subs []core.Subscription) []core.EntityRef {
	var refs []core.EntityRef
	for _, sub := range subs {
		for _, f := range sub.Events {
			if id, ok := f.Match["item"].(string); ok {
				refs = append(refs, ref(id))
			}
		}
	}
	return refs
}

func (s *fakeSource) Webhook(_ context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	if http.Header(headers).Get("X-Secret") != "s3cret" {
		return nil, fmt.Errorf("bad secret: %w", core.ErrUnauthorized)
	}
	if string(body) == "" {
		return nil, fmt.Errorf("empty body")
	}
	return []core.EntityRef{ref(string(body))}, nil
}

func (s *fakeSource) Fetch(_ context.Context, r core.EntityRef) (core.EntitySnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	labels, ok := s.labels[r.ID]
	if !ok {
		return core.EntitySnapshot{}, fmt.Errorf("item %s: %w", r.ID, core.ErrNotFound)
	}
	list := make([]any, 0, len(labels))
	for _, l := range labels {
		list = append(list, l)
	}
	return core.EntitySnapshot{Ref: r, Data: map[string]any{"labels": list}, TakenAt: s.clock.Now()}, nil
}

// labelDiffer emits test.label_added for new labels; the first read
// compares with the empty set. Actor "bot" is a bot.
type labelDiffer struct{ actor string }

func (d labelDiffer) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	before := map[string]bool{}
	if prev != nil {
		for _, l := range prev.Data["labels"].([]any) {
			before[l.(string)] = true
		}
	}
	var out []core.Event
	for _, l := range cur.Data["labels"].([]any) {
		name := l.(string)
		if before[name] {
			continue
		}
		subject := "test:" + cur.Ref.ID
		out = append(out, core.Event{Type: "test.label_added", Subject: subject,
			Actor: core.Actor{Login: d.actor, Bot: d.actor == "bot"}, Data: map[string]any{"label": name},
			DedupeKey: subject + ":test.label_added:" + name, At: cur.TakenAt})
	}
	return out, nil
}

// recordingRouter records routed events.
type recordingRouter struct {
	mu  sync.Mutex
	evs []core.Event
	err error
}

func (r *recordingRouter) Route(_ context.Context, ev core.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.evs = append(r.evs, ev)
	return nil
}

func (r *recordingRouter) keys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, e := range r.evs {
		out = append(out, e.DedupeKey)
	}
	return out
}

// recordingQueue records enqueued refs.
type recordingQueue struct {
	mu   sync.Mutex
	refs []core.EntityRef
}

func (q *recordingQueue) Enqueue(r core.EntityRef) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.refs = append(q.refs, r)
}

func (q *recordingQueue) ids() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []string{}
	for _, r := range q.refs {
		out = append(out, r.ID)
	}
	return out
}

func registry[T any](items map[string]T) *core.Registry[T] {
	reg := core.NewRegistry[T]()
	for _, k := range slices.Sorted(maps.Keys(items)) {
		_ = reg.Register(k, items[k])
	}
	return reg
}

func ev(typ, subject, key string, data map[string]any) core.Event {
	return core.Event{Type: typ, Subject: subject, DedupeKey: key, Data: data, At: t0, Actor: core.Actor{Login: "alice"}}
}

func joined(s []string) string { return strings.Join(s, ",") }
