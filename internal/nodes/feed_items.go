package nodes

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

const (
	feedItemsDefaultLimit = 50
	feedItemsMaxLimit     = 200
)

// FeedItems reads the items of a configured feed.
type FeedItems struct {
	def   core.NodeDef
	feeds FeedReader
}

// NewFeedItems returns the feed.items node type.
func NewFeedItems(def core.NodeDef, feeds FeedReader) *FeedItems {
	return &FeedItems{def: def, feeds: feeds}
}

// Ports returns the declared ports.
func (n *FeedItems) Ports(core.NodeSpec) []string { return portNames(n.def) }

func templated(v any) bool {
	s, ok := v.(string)
	return ok && strings.Contains(s, "{{")
}

func parseFeedLimit(v any) (int, error) {
	bad := fmt.Errorf("attribute \"limit\" must be a number from 1 to %d", feedItemsMaxLimit)
	var n int
	switch t := v.(type) {
	case int:
		n = t
	case int64:
		n = int(t)
	case float64:
		n = int(t)
		if float64(n) != t {
			return 0, bad
		}
	case string:
		var err error
		if n, err = strconv.Atoi(strings.TrimSpace(t)); err != nil {
			return 0, bad
		}
	default:
		return 0, bad
	}
	if n < 1 || n > feedItemsMaxLimit {
		return 0, bad
	}
	return n, nil
}

func parseSince(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("attribute \"since\" must be an RFC 3339 time, like 2024-01-02T15:04:05Z")
	}
	return t, nil
}

// Validate checks feed, since, id and limit.
func (n *FeedItems) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	if v, ok := spec.Attrs["limit"]; ok && !templated(v) {
		if _, err := parseFeedLimit(v); err != nil {
			probs = append(probs, problem(spec, "limit", "%v", err))
		}
	}
	if s, ok := spec.Attrs["since"].(string); ok && !templated(s) && strings.TrimSpace(s) != "" {
		if _, err := parseSince(s); err != nil {
			probs = append(probs, problem(spec, "since", "%v", err))
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute reads the feed live and outputs items, newest first, and truncated.
func (n *FeedItems) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	q := core.FeedQuery{Feed: strings.TrimSpace(str(attrs, "feed")), ID: str(attrs, "id"), Limit: feedItemsDefaultLimit}
	if q.Feed == "" {
		return core.Outcome{}, fmt.Errorf("node %s: attribute \"feed\" is empty", spec.ID)
	}
	if v, ok := attrs["limit"]; ok {
		if q.Limit, err = parseFeedLimit(v); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
	}
	if s := strings.TrimSpace(str(attrs, "since")); s != "" {
		if q.Since, err = parseSince(s); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
	}
	out, err := effect(ctx, x, spec, "items", func(ctx context.Context) (any, error) {
		page, err := n.feeds.Items(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("read feed %s: %w", q.Feed, err)
		}
		if page.Items == nil {
			page.Items = []core.FeedItem{}
		}
		return map[string]any{"items": page.Items, "truncated": page.Truncated}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
