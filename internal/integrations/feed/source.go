package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"orc/internal/core"
)

// itemState is one item of a snapshot: what the event carries.
type itemState struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Link       string   `json:"link"`
	Published  string   `json:"published"` // RFC 3339 UTC
	Author     string   `json:"author"`
	Categories []string `json:"categories"`
}

type feedState struct {
	Feed  string      `json:"feed"`
	Items []itemState `json:"items"`
}

// Source is the core.Source of the configured feeds: one entity per feed,
// with its items.
type Source struct {
	client *client
	names  []string
	clock  core.Clock
}

// NewSource returns the source of the feeds the client reads.
func NewSource(c *client, clock core.Clock) *Source {
	return &Source{client: c, names: sortedNames(c.feeds), clock: clock}
}

func feedRef(name string) core.EntityRef {
	return core.EntityRef{Source: Name, Kind: "feed", ID: name}
}

// Changed returns every feed: a feed cannot be asked for changes, so each
// pass fetches them all.
func (s *Source) Changed(_ context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	refs := make([]core.EntityRef, 0, len(s.names))
	for _, n := range s.names {
		refs = append(refs, feedRef(n))
	}
	return refs, since, nil
}

// Webhook refuses: feeds are polled.
func (s *Source) Webhook(context.Context, map[string][]string, []byte) ([]core.EntityRef, error) {
	return nil, fmt.Errorf("feed: webhooks are not supported: %w", core.ErrUnauthorized)
}

// Subscribed returns nothing: the feeds are polled by Changed.
func (s *Source) Subscribed([]core.Subscription) []core.EntityRef { return nil }

// Fetch reads the feed; an item without a time takes the time of this
// snapshot as published. A failed fetch is an error, so the last good
// snapshot stays.
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	items, err := s.client.fetch(ctx, ref.ID)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	now := s.clock.Now()
	st := feedState{Feed: ref.ID, Items: make([]itemState, 0, len(items))}
	for _, it := range items {
		t := it.Time()
		if t.IsZero() {
			t = now
		}
		cats := it.Categories
		if cats == nil {
			cats = []string{}
		}
		st.Items = append(st.Items, itemState{ID: it.ID, Title: it.Title, Link: it.Link,
			Published: t.UTC().Format(time.RFC3339), Author: it.Author, Categories: cats})
	}
	data, err := convert[map[string]any](st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: now}, nil
}

func convert[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	return out, nil
}
