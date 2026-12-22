package feed

import (
	"fmt"

	"orc/internal/core"
)

// EventItem is the event type of a new item of a feed.
const EventItem = Name + ".item"

// Differ emits feed.item for each item whose id is not in the previous
// snapshot. The first snapshot of a feed is a baseline without events.
type Differ struct{}

// NewDiffer returns the differ.
func NewDiffer() *Differ { return &Differ{} }

// Diff returns the events between prev (nil on the first read) and cur.
func (Differ) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	if prev == nil {
		return nil, nil
	}
	c, err := convert[feedState](cur.Data)
	if err != nil {
		return nil, err
	}
	p, err := convert[feedState](prev.Data)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(p.Items))
	for _, it := range p.Items {
		known[it.ID] = true
	}
	subject := Name + ":" + c.Feed
	var out []core.Event
	seen := map[string]bool{}
	for _, it := range c.Items {
		if known[it.ID] || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		cats := it.Categories
		if cats == nil {
			cats = []string{}
		}
		out = append(out, core.Event{Type: EventItem, Subject: subject, At: cur.TakenAt,
			DedupeKey: fmt.Sprintf("%s:%s:%s", Name, c.Feed, it.ID),
			Data: map[string]any{
				"feed": c.Feed, "id": it.ID, "title": it.Title, "link": it.Link,
				"published": it.Published, "author": it.Author, "categories": cats,
			}})
	}
	return out, nil
}

// eventTypes are the event types the differ emits.
func eventTypes() []string { return []string{EventItem} }
