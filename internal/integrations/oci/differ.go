package oci

import (
	"fmt"
	"sort"

	"orc/internal/core"
)

// EventTagged is the event type of a new tag or a tag with a new digest.
const EventTagged = Name + ".tagged"

// Differ emits oci.tagged for each tag that is new or has a new digest. The
// first snapshot of a repository is a baseline without events.
type Differ struct{}

// NewDiffer returns the differ.
func NewDiffer() *Differ { return &Differ{} }

// Diff returns the events between prev (nil on the first read) and cur.
func (Differ) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	if prev == nil {
		return nil, nil
	}
	c, err := convert[repoState](cur.Data)
	if err != nil {
		return nil, err
	}
	p, err := convert[repoState](prev.Data)
	if err != nil {
		return nil, err
	}
	subject := fmt.Sprintf("%s:%s/%s", Name, c.Registry, c.Repository)
	tags := make([]string, 0, len(c.Tags))
	for t := range c.Tags {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	var out []core.Event
	for _, t := range tags {
		now := c.Tags[t]
		old, had := p.Tags[t]
		if had && old.Digest == now.Digest {
			continue
		}
		data := map[string]any{
			"registry": c.Registry, "repository": c.Repository, "tag": t,
			"digest": now.Digest, "media_type": now.MediaType,
		}
		if had {
			data["previous_digest"] = old.Digest
		}
		out = append(out, core.Event{Type: EventTagged, Subject: subject, Data: data, At: cur.TakenAt,
			DedupeKey: fmt.Sprintf("%s:%s:%s@%s", subject, EventTagged, t, now.Digest)})
	}
	return out, nil
}

// eventTypes are the event types the differ emits.
func eventTypes() []string { return []string{EventTagged} }
