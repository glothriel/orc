package jira

import "context"

// Issues adapts the Client to nodes.JiraIssues (jira.labels, jira.fields).
type Issues struct{ c *Client }

// NewIssues returns the issue boundary.
func NewIssues(c *Client) *Issues { return &Issues{c: c} }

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
