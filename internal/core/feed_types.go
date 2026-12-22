package core

import "time"

// FeedItem is one item of a feed as the node feed.items outputs it. Times are
// RFC 3339 UTC, empty when the feed gives none.
type FeedItem struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Link       string   `json:"link"`
	Published  string   `json:"published"`
	Updated    string   `json:"updated"`
	Author     string   `json:"author"`
	Categories []string `json:"categories"`
	Summary    string   `json:"summary"`
	Content    string   `json:"content"`
}

// FeedQuery selects items of a configured feed.
type FeedQuery struct {
	// Feed is the name in plugins.feed.feeds.
	Feed string
	// Since keeps items published or updated at or after it; the zero time
	// keeps all, including items without a time.
	Since time.Time
	// ID keeps the item with that id only; empty keeps all.
	ID string
	// Limit is the most items returned.
	Limit int
}

// FeedPage is the items matching a FeedQuery, newest first.
type FeedPage struct {
	Items []FeedItem
	// Truncated is true when more items matched than Limit.
	Truncated bool
}
