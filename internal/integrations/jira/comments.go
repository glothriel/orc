package jira

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"orc/internal/core"
)

// propertyKey is the comment property holding the orc marker.
const propertyKey = "orc"

// Comments writes idempotent issue comments: the marker is kept in the
// comment property "orc".
type Comments struct {
	c *Client
}

// NewComments returns the comment boundary.
func NewComments(c *Client) *Comments { return &Comments{c: c} }

// Upsert writes the comment or updates the one carrying the marker.
func (cs *Comments) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	existing, err := cs.c.comments(ctx, spec.Target, "properties")
	if err != nil {
		return core.Comment{}, err
	}
	body := Doc(spec.Body)
	for _, c := range existing {
		if !hasMarker(c, spec.Marker) {
			continue
		}
		if TextOf(c.Body) == TextOf(body) {
			return cs.comment(spec.Target, c.ID), nil
		}
		if err := cs.c.do(ctx, http.MethodPut, fmt.Sprintf("/rest/api/3/issue/%s/comment/%s", spec.Target, c.ID),
			map[string]any{"body": body}, nil); err != nil {
			return core.Comment{}, err
		}
		return cs.comment(spec.Target, c.ID), nil
	}
	var out apiComment
	if err := cs.c.do(ctx, http.MethodPost, fmt.Sprintf("/rest/api/3/issue/%s/comment", spec.Target), map[string]any{
		"body":       body,
		"properties": []property{{Key: propertyKey, Value: map[string]any{"marker": spec.Marker}}},
	}, &out); err != nil {
		return core.Comment{}, err
	}
	return cs.comment(spec.Target, out.ID), nil
}

func hasMarker(c apiComment, marker string) bool {
	for _, p := range c.Properties {
		if p.Key == propertyKey && p.Value["marker"] == marker {
			return true
		}
	}
	return false
}

func (cs *Comments) comment(issue, id string) core.Comment {
	return core.Comment{ID: id, URL: fmt.Sprintf("%s/browse/%s?focusedCommentId=%s", cs.c.base, url.PathEscape(issue), id)}
}
