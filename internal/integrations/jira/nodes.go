package jira

import (
	"context"

	"orc/internal/core"
)

// Issues adapts the Client to nodes.JiraIssues (jira.labels, jira.fields).
type Issues struct {
	c *Client
	// scope is plugins.jira.jql; empty reads unscoped.
	scope string
}

// NewIssues returns the issue boundary.
func NewIssues(c *Client, scope string) *Issues { return &Issues{c: c, scope: scope} }

// Labels returns the labels of the issue.
func (i *Issues) Labels(ctx context.Context, key string) ([]string, error) {
	return i.c.Labels(ctx, key)
}

// UpdateLabels removes, then adds, labels in one request.
func (i *Issues) UpdateLabels(ctx context.Context, key string, add, remove []string) error {
	return i.c.UpdateLabels(ctx, key, add, remove)
}

// SetFields sets fields by ID or unique name, with no allow-list.
func (i *Issues) SetFields(ctx context.Context, key string, fields map[string]any) error {
	return i.c.EditAnyFields(ctx, key, fields)
}

// Issue reads an issue within the scope.
func (i *Issues) Issue(ctx context.Context, key string, fields []string) (core.JiraIssueDetail, error) {
	return i.c.Issue(ctx, i.scope, key, fields)
}

// Comments reads the first limit comments of an issue within the scope.
func (i *Issues) Comments(ctx context.Context, key string, limit int) ([]core.JiraIssueComment, int, error) {
	return i.c.Comments(ctx, i.scope, key, 0, limit)
}

// Search runs jql within the scope.
func (i *Issues) Search(ctx context.Context, jql, order string, fields []string, limit int) (core.JiraSearchPage, error) {
	return i.c.Search(ctx, i.scope, jql, order, fields, limit, "")
}
