package jira

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"orc/internal/core"
)

// Comments writes idempotent issue comments: the marker is kept in the
// body, as a last paragraph linking "orc" to markerURL + marker.
type Comments struct {
	c *Client
}

// NewComments returns the comment boundary.
func NewComments(c *Client) *Comments { return &Comments{c: c} }

// Upsert writes the comment or updates the one carrying the marker.
func (cs *Comments) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	existing, err := cs.c.comments(ctx, spec.Target)
	if err != nil {
		return core.Comment{}, err
	}
	body := withMarker(Doc(spec.Body), spec.Marker)
	for _, c := range existing {
		if markerOf(c.Body) != spec.Marker {
			continue
		}
		if TextOf(c.Body) == TextOf(body) { // the marker is equal, the text is compared
			return cs.comment(spec.Target, c.ID), nil
		}
		if err := cs.c.do(ctx, http.MethodPut, fmt.Sprintf("/rest/api/3/issue/%s/comment/%s", spec.Target, c.ID),
			map[string]any{"body": body}, nil); err != nil {
			return core.Comment{}, err
		}
		return cs.comment(spec.Target, c.ID), nil
	}
	var out apiComment
	if err := cs.c.do(ctx, http.MethodPost, fmt.Sprintf("/rest/api/3/issue/%s/comment", spec.Target),
		map[string]any{"body": body}, &out); err != nil {
		return core.Comment{}, err
	}
	return cs.comment(spec.Target, out.ID), nil
}

func (cs *Comments) comment(issue, id string) core.Comment {
	return core.Comment{ID: id, URL: fmt.Sprintf("%s/browse/%s?focusedCommentId=%s", cs.c.base, url.PathEscape(issue), id)}
}
