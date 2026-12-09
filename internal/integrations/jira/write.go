package jira

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// maxAllowedValues is how many allowed values of a field EditMeta returns.
const maxAllowedValues = 20

// docType is the schema type of rich-text fields: their values are given
// as text and sent as ADF.
const docType = "doc"

// EditableField is a field of an issue that can be edited: its id, name,
// type (the schema type) and the values it allows, truncated to
// maxAllowedValues (Truncated tells there are more).
type EditableField struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Allowed   []string `json:"allowed,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

// AddComment writes a comment of text carrying orc's marker, so it never
// counts as a human comment, and returns its ID.
func (c *Client) AddComment(ctx context.Context, key, text, marker string) (string, error) {
	var out apiComment
	body := withMarker(Doc(text), marker)
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/rest/api/3/issue/%s/comment", url.PathEscape(key)),
		map[string]any{"body": body}, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// UpdateLabels adds and removes labels in one request; with nothing to
// add or remove it sends nothing.
func (c *Client) UpdateLabels(ctx context.Context, key string, add, remove []string) error {
	var ops []any
	for _, l := range add {
		ops = append(ops, map[string]any{"add": l})
	}
	for _, l := range remove {
		ops = append(ops, map[string]any{"remove": l})
	}
	if len(ops) == 0 {
		return nil
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/rest/api/3/issue/%s", url.PathEscape(key)),
		map[string]any{"update": map[string]any{"labels": ops}}, nil)
}

type editMetaResponse struct {
	Fields map[string]struct {
		Name   string `json:"name"`
		Schema struct {
			Type string `json:"type"`
		} `json:"schema"`
		AllowedValues []map[string]any `json:"allowedValues"`
	} `json:"fields"`
}

// EditMeta lists the fields of an issue that can be edited, sorted by ID.
func (c *Client) EditMeta(ctx context.Context, key string) ([]EditableField, error) {
	var res editMetaResponse
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/rest/api/3/issue/%s/editmeta", url.PathEscape(key)), nil, &res); err != nil {
		return nil, err
	}
	out := make([]EditableField, 0, len(res.Fields))
	for id, f := range res.Fields {
		ef := EditableField{ID: id, Name: f.Name, Type: f.Schema.Type}
		for _, v := range f.AllowedValues {
			if len(ef.Allowed) == maxAllowedValues {
				ef.Truncated = true
				break
			}
			ef.Allowed = append(ef.Allowed, allowedLabel(v))
		}
		out = append(out, ef)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// allowedLabel is the readable form of an allowed value: its value, name
// or ID.
func allowedLabel(v map[string]any) string {
	for _, k := range []string{"value", "name", "id"} {
		if s, ok := v[k].(string); ok && s != "" {
			return s
		}
	}
	return fmt.Sprint(v)
}

// EditFields sets fields of an issue, only those whose ID is in allowed:
// an empty allowed refuses every field. Each key of fields is a field ID
// or a field name unique in the editmeta of the issue (else the error lists
// the candidates). A field not allowed is refused before the update is
// sent. Values of rich-text fields (type "doc") are text and become ADF;
// others are sent as they are.
func (c *Client) EditFields(ctx context.Context, key string, fields map[string]any, allowed []string) error {
	return c.editFields(ctx, key, fields, func(id string) bool { return slices.Contains(allowed, id) })
}

// EditAnyFields is EditFields without an allow-list: any editable field.
func (c *Client) EditAnyFields(ctx context.Context, key string, fields map[string]any) error {
	return c.editFields(ctx, key, fields, func(string) bool { return true })
}

func (c *Client) editFields(ctx context.Context, key string, fields map[string]any, allow func(id string) bool) error {
	if len(fields) == 0 {
		return nil
	}
	meta, err := c.EditMeta(ctx, key)
	if err != nil {
		return err
	}
	update := map[string]any{}
	for name, v := range fields {
		f, err := resolveField(meta, name)
		if err != nil {
			return err
		}
		if !allow(f.ID) {
			return fmt.Errorf("jira: field %q (%s) is not allowed", name, f.ID)
		}
		if _, dup := update[f.ID]; dup {
			return fmt.Errorf("jira: field %q given twice", f.ID)
		}
		if f.Type == docType {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("jira: field %q (%s) takes text", name, f.ID)
			}
			v = Doc(s)
		}
		update[f.ID] = v
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/rest/api/3/issue/%s", url.PathEscape(key)),
		map[string]any{"fields": update}, nil)
}

// resolveField finds a field by ID, else by a name that is unique.
func resolveField(meta []EditableField, name string) (EditableField, error) {
	for _, f := range meta {
		if f.ID == name {
			return f, nil
		}
	}
	var found []EditableField
	for _, f := range meta {
		if strings.EqualFold(f.Name, name) {
			found = append(found, f)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return EditableField{}, fmt.Errorf("jira: no editable field %q", name)
	}
	cands := make([]string, len(found))
	for i, f := range found {
		cands[i] = fmt.Sprintf("%s (%s)", f.ID, f.Name)
	}
	return EditableField{}, fmt.Errorf("jira: field name %q is ambiguous, use an ID: %s", name, strings.Join(cands, ", "))
}

// Labels returns the labels of an issue.
func (c *Client) Labels(ctx context.Context, key string) ([]string, error) {
	var res struct {
		Fields struct {
			Labels []string `json:"labels"`
		} `json:"fields"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/rest/api/3/issue/%s?fields=labels", url.PathEscape(key)), nil, &res); err != nil {
		return nil, err
	}
	if res.Fields.Labels == nil {
		return []string{}, nil
	}
	return res.Fields.Labels, nil
}
