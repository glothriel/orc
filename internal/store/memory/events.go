package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"orc/internal/core"
)

// Snapshots is an in-memory core.SnapshotStore.
type Snapshots struct {
	mu    sync.Mutex
	snaps map[core.EntityRef]core.EntitySnapshot
}

// NewSnapshots returns an empty store.
func NewSnapshots() *Snapshots {
	return &Snapshots{snaps: map[core.EntityRef]core.EntitySnapshot{}}
}

// Get returns the snapshot of an entity, or nil when none was stored.
func (s *Snapshots) Get(_ context.Context, ref core.EntityRef) (*core.EntitySnapshot, error) {
	s.mu.Lock()
	snap, ok := s.snaps[ref]
	s.mu.Unlock()
	if !ok {
		return nil, nil
	}
	c, err := clone(snap)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// Put replaces the snapshot of an entity.
func (s *Snapshots) Put(_ context.Context, snap core.EntitySnapshot) error {
	c, err := clone(snap)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snaps[snap.Ref] = c
	return nil
}

type inboxEntry struct {
	ev     core.Event
	routed bool
}

// Inbox is an in-memory core.Inbox.
type Inbox struct {
	mu      sync.Mutex
	entries []*inboxEntry
	byKey   map[string]*inboxEntry
}

// NewInbox returns an empty inbox.
func NewInbox() *Inbox {
	return &Inbox{byKey: map[string]*inboxEntry{}}
}

// Add stores an event unless its DedupeKey is known.
func (s *Inbox) Add(_ context.Context, ev core.Event) (bool, error) {
	c, err := clone(ev)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byKey[ev.DedupeKey]; ok {
		return false, nil
	}
	e := &inboxEntry{ev: c}
	s.entries = append(s.entries, e)
	s.byKey[ev.DedupeKey] = e
	return true, nil
}

// MarkRouted marks an event as routed; unknown keys are ignored.
func (s *Inbox) MarkRouted(_ context.Context, dedupeKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.byKey[dedupeKey]; ok {
		e.routed = true
	}
	return nil
}

// Unrouted returns events not marked routed, in insertion order.
func (s *Inbox) Unrouted(_ context.Context) ([]core.Event, error) {
	return s.collect(func(e *inboxEntry) bool { return !e.routed })
}

// Since returns events with At >= t, ordered by At then insertion.
func (s *Inbox) Since(_ context.Context, t time.Time) ([]core.Event, error) {
	out, err := s.collect(func(e *inboxEntry) bool { return !e.ev.At.Before(t) })
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, err
}

func (s *Inbox) collect(keep func(*inboxEntry) bool) ([]core.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Event
	for _, e := range s.entries {
		if !keep(e) {
			continue
		}
		c, err := clone(e.ev)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// Subscriptions is an in-memory core.SubscriptionStore.
type Subscriptions struct {
	mu   sync.Mutex
	subs map[string]core.Subscription
}

// NewSubscriptions returns an empty store.
func NewSubscriptions() *Subscriptions {
	return &Subscriptions{subs: map[string]core.Subscription{}}
}

// Add stores (or replaces) a subscription.
func (s *Subscriptions) Add(_ context.Context, sub core.Subscription) error {
	c, err := clone(sub)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs[sub.ID] = c
	return nil
}

// Remove deletes a subscription; unknown IDs are ignored.
func (s *Subscriptions) Remove(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subs, id)
	return nil
}

// Matching returns the subscriptions listening to the event type, by ID.
func (s *Subscriptions) Matching(_ context.Context, ev core.Event) ([]core.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Subscription
	for _, sub := range s.subs {
		if _, ok := sub.Filter(ev.Type); !ok {
			continue
		}
		c, err := clone(sub)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// All returns every subscription, by ID.
func (s *Subscriptions) All(_ context.Context) ([]core.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Subscription
	for _, sub := range s.subs {
		c, err := clone(sub)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ForWorkflowRun returns the workflow run's subscriptions, by ID.
func (s *Subscriptions) ForWorkflowRun(_ context.Context, workflowRunID string) ([]core.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Subscription
	for _, sub := range s.subs {
		if sub.WorkflowRunID != workflowRunID {
			continue
		}
		c, err := clone(sub)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Cursors is an in-memory core.CursorStore.
type Cursors struct {
	mu      sync.Mutex
	cursors map[string]core.PollCursor
}

// NewCursors returns an empty store.
func NewCursors() *Cursors {
	return &Cursors{cursors: map[string]core.PollCursor{}}
}

// Get returns a cursor; ErrNotFound when it was never stored.
func (s *Cursors) Get(_ context.Context, name string) (core.PollCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[name]
	if !ok {
		return core.PollCursor{}, fmt.Errorf("cursor %s: %w", name, core.ErrNotFound)
	}
	return c, nil
}

// Put stores a cursor.
func (s *Cursors) Put(_ context.Context, c core.PollCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[c.Name] = c
	return nil
}
