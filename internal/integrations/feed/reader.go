package feed

import (
	"context"
	"sort"
	"time"

	"orc/internal/core"
)

// Reader adapts the client to nodes.FeedReader (feed.items).
type Reader struct{ c *client }

func newReader(c *client) *Reader { return &Reader{c: c} }

// Items fetches the feed and filters, sorts and truncates its items.
func (r *Reader) Items(ctx context.Context, q core.FeedQuery) (core.FeedPage, error) {
	items, err := r.c.fetch(ctx, q.Feed)
	if err != nil {
		return core.FeedPage{}, err
	}
	return selectItems(items, q), nil
}

// selectItems keeps the items matching q, newest first by the later of published and updated (items without a time
// last, in feed order), at most q.Limit.
func selectItems(items []Item, q core.FeedQuery) core.FeedPage {
	var kept []Item
	for _, it := range items {
		if q.ID != "" && it.ID != q.ID {
			continue
		}
		if !q.Since.IsZero() && !atOrAfter(it, q.Since) {
			continue
		}
		kept = append(kept, it)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := latest(kept[i]), latest(kept[j])
		if a.IsZero() || b.IsZero() {
			return !a.IsZero() && b.IsZero()
		}
		return a.After(b)
	})
	page := core.FeedPage{Items: []core.FeedItem{}}
	if q.Limit > 0 && len(kept) > q.Limit {
		kept, page.Truncated = kept[:q.Limit], true
	}
	for _, it := range kept {
		page.Items = append(page.Items, toFeedItem(it))
	}
	return page
}

// latest is the later of the published and updated times; zero when neither.
func latest(it Item) time.Time {
	if it.Updated.After(it.Published) {
		return it.Updated
	}
	return it.Published
}

// atOrAfter is true when the item was published or updated at or after t.
func atOrAfter(it Item, t time.Time) bool {
	return (!it.Published.IsZero() && !it.Published.Before(t)) || (!it.Updated.IsZero() && !it.Updated.Before(t))
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func toFeedItem(it Item) core.FeedItem {
	cats := it.Categories
	if cats == nil {
		cats = []string{}
	}
	return core.FeedItem{
		ID: it.ID, Title: it.Title, Link: it.Link,
		Published: rfc3339(it.Published), Updated: rfc3339(it.Updated),
		Author: it.Author, Categories: cats, Summary: it.Summary, Content: it.Content,
	}
}
