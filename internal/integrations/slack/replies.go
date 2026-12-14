package slack

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"orc/internal/core"
)

// MarkerEventType is the metadata event type of messages posted by orc.
const MarkerEventType = "orc_reply"

// Replies posts idempotent thread replies: the marker is kept in the
// metadata of the message.
type Replies struct {
	c *Client
}

// NewReplies returns the comment boundary of threads.
func NewReplies(c *Client) *Replies { return &Replies{c: c} }

// Upsert returns the reply of the thread carrying the marker, or posts the
// body into the thread with the marker as metadata. Target is
// "<channel>:<thread ts>"; an existing reply is returned unchanged.
func (r *Replies) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	channel, threadTS, ok := strings.Cut(strings.TrimPrefix(spec.Target, SourceName+":"), ":")
	if !ok || channel == "" || threadTS == "" {
		return core.Comment{}, fmt.Errorf("slack thread %q: want <channel>:<thread ts>", spec.Target)
	}
	existing, err := r.c.replies(ctx, channel, threadTS)
	if err != nil {
		return core.Comment{}, err
	}
	for _, m := range existing {
		if m.Metadata != nil && m.Metadata.EventType == MarkerEventType && m.Metadata.EventPayload["marker"] == spec.Marker {
			return reply(channel, m.TS), nil
		}
	}
	id, err := r.c.postMessage(ctx, channel, threadTS, spec.Body,
		&metadata{EventType: MarkerEventType, EventPayload: map[string]any{"marker": spec.Marker}})
	if err != nil {
		return core.Comment{}, err
	}
	return reply(channel, id), nil
}

func reply(channel, ts string) core.Comment {
	return core.Comment{ID: ts, URL: "https://slack.com/app_redirect?channel=" + url.QueryEscape(channel) + "&message_ts=" + url.QueryEscape(ts)}
}

// Threads starts idempotent threads: the marker is kept in the metadata of
// the first message.
type Threads struct {
	c *Client
}

// NewThreads returns the thread-starting boundary.
func NewThreads(c *Client) *Threads { return &Threads{c: c} }

// Upsert returns the top-level message of the channel carrying the marker,
// or posts the body into the channel with the marker as metadata. Target is
// the channel id; the result ID is the thread ts.
func (t *Threads) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	channel := spec.Target
	if channel == "" {
		return core.Comment{}, fmt.Errorf("slack channel: empty")
	}
	existing, err := t.c.history(ctx, channel)
	if err != nil {
		return core.Comment{}, err
	}
	for _, m := range existing {
		if m.Metadata != nil && m.Metadata.EventType == MarkerEventType && m.Metadata.EventPayload["marker"] == spec.Marker {
			return reply(channel, m.TS), nil
		}
	}
	id, err := t.c.postMessage(ctx, channel, "", spec.Body,
		&metadata{EventType: MarkerEventType, EventPayload: map[string]any{"marker": spec.Marker}})
	if err != nil {
		return core.Comment{}, err
	}
	return reply(channel, id), nil
}
