package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"orc/internal/core"
)

// WriteCapability is the name of the capability with the write tools.
const WriteCapability = "jira.write"

// agentMarker is the marker of the comments the agent tools write.
const agentMarker = "agent"

// reservedLabelPrefix starts the labels orc owns; agents never touch them.
const reservedLabelPrefix = "orc:"

type writeCapability struct {
	client *Client
}

var _ core.Capability = writeCapability{}

// Name is the name in `capabilities`.
func (writeCapability) Name() string { return WriteCapability }

type writeParams struct {
	Issues  []string `json:"issues"`
	Comment bool     `json:"comment"`
	Labels  bool     `json:"labels"`
	Fields  []string `json:"fields"`
}

// Tools returns the write tools; each is offered only when the grant asks
// for it, and all touch only the issues of the grant.
func (c writeCapability) Tools(params json.RawMessage) ([]core.CapabilityTool, error) {
	var p writeParams
	if s := bytes.TrimSpace(params); len(s) > 0 && string(s) != "null" {
		dec := json.NewDecoder(bytes.NewReader(s))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("jira.write: parameters: %w", err)
		}
	}
	if len(p.Issues) == 0 {
		return nil, errors.New("jira.write: parameter issues is required")
	}
	for _, k := range p.Issues {
		if !issueKeyRE.MatchString(k) {
			return nil, fmt.Errorf("jira.write: parameter issues: invalid issue key %q", k)
		}
	}
	for _, f := range p.Fields {
		if strings.TrimSpace(f) == "" {
			return nil, errors.New("jira.write: parameter fields: empty entry")
		}
	}
	t := &writeTools{client: c.client, issues: p.Issues, fields: p.Fields}
	const keyProp = `"key":{"type":"string","description":"issue key, like PROJ-123"}`
	var tools []core.CapabilityTool
	if p.Comment {
		tools = append(tools, core.CapabilityTool{
			Name:        "jira_add_comment",
			Description: "Adds a comment to one of the issues granted to you.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` + keyProp +
				`,"text":{"type":"string"}},"required":["key","text"],"additionalProperties":false}`),
			Call: t.addComment,
		})
	}
	if p.Labels {
		tools = append(tools, core.CapabilityTool{
			Name:        "jira_update_labels",
			Description: "Adds and removes labels of one of the issues granted to you. Labels starting with orc: are refused.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` + keyProp +
				`,"add":{"type":"array","items":{"type":"string"}},"remove":{"type":"array","items":{"type":"string"}}},` +
				`"required":["key"],"additionalProperties":false}`),
			Call: t.updateLabels,
		})
	}
	if len(p.Fields) > 0 {
		tools = append(tools,
			core.CapabilityTool{
				Name:        "jira_editable_fields",
				Description: "Lists the fields you may edit on one of the issues granted to you: id, name, type and allowed values (truncated).",
				InputSchema: json.RawMessage(`{"type":"object","properties":{` + keyProp +
					`},"required":["key"],"additionalProperties":false}`),
				Call: t.editableFields,
			},
			core.CapabilityTool{
				Name: "jira_edit_fields",
				Description: "Sets fields of one of the issues granted to you. fields maps a field id, or a name unique on the issue, to its " +
					"value; rich-text fields take text, others their JSON value.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{` + keyProp +
					`,"fields":{"type":"object","minProperties":1}},"required":["key","fields"],"additionalProperties":false}`),
				Call: t.editFields,
			},
		)
	}
	return tools, nil
}

type writeTools struct {
	client *Client
	issues []string
	fields []string
}

func (t *writeTools) checkKey(key string) error {
	if !slices.Contains(t.issues, key) {
		return fmt.Errorf("issue %q is not one you may write", key)
	}
	return nil
}

func recordIssueEffect(ctx context.Context, label string) {
	core.RecordEffect(ctx, core.Effect{Kind: core.EffectKindIssue, Label: label})
}

func (t *writeTools) addComment(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key  string `json:"key"`
		Text string `json:"text"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	if err := t.checkKey(in.Key); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Text) == "" {
		return "", errors.New("text is empty")
	}
	id, err := t.client.AddComment(ctx, in.Key, in.Text, agentMarker)
	if err != nil {
		return "", err
	}
	recordIssueEffect(ctx, "Comment added to jira:"+in.Key)
	return fmt.Sprintf("comment %s added to %s", id, in.Key), nil
}

func (t *writeTools) updateLabels(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key    string   `json:"key"`
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	if err := t.checkKey(in.Key); err != nil {
		return "", err
	}
	for _, l := range slices.Concat(in.Add, in.Remove) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), reservedLabelPrefix) {
			return "", fmt.Errorf("label %q is refused: labels starting with %s belong to orc", l, reservedLabelPrefix)
		}
	}
	if len(in.Add)+len(in.Remove) == 0 {
		return "", errors.New("nothing to add or remove")
	}
	if err := t.client.UpdateLabels(ctx, in.Key, in.Add, in.Remove); err != nil {
		return "", err
	}
	recordIssueEffect(ctx, "Labels updated on jira:"+in.Key)
	return "labels of " + in.Key + " updated", nil
}

// allowedFields returns the editable fields of the issue that the grant
// names, each by id or by a name unique in the editmeta.
func (t *writeTools) allowedFields(ctx context.Context, key string) ([]EditableField, error) {
	meta, err := t.client.EditMeta(ctx, key)
	if err != nil {
		return nil, err
	}
	var out []EditableField
	for _, name := range t.fields {
		if f, err := resolveField(meta, name); err == nil && !slices.ContainsFunc(out, func(o EditableField) bool { return o.ID == f.ID }) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (t *writeTools) editableFields(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key string `json:"key"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	if err := t.checkKey(in.Key); err != nil {
		return "", err
	}
	fields, err := t.allowedFields(ctx, in.Key)
	if err != nil {
		return "", err
	}
	if fields == nil {
		fields = []EditableField{}
	}
	return CapJSON(fields, MaxAnswerBytes)
}

func (t *writeTools) editFields(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key    string         `json:"key"`
		Fields map[string]any `json:"fields"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	if err := t.checkKey(in.Key); err != nil {
		return "", err
	}
	if len(in.Fields) == 0 {
		return "", errors.New("fields is empty")
	}
	allowed, err := t.allowedFields(ctx, in.Key)
	if err != nil {
		return "", err
	}
	if len(allowed) == 0 {
		return "", errors.New("none of the fields of the grant is editable on this issue")
	}
	ids := make([]string, len(allowed))
	for i, f := range allowed {
		ids[i] = f.ID
	}
	if err := t.client.EditFields(ctx, in.Key, in.Fields, ids); err != nil {
		return "", err
	}
	recordIssueEffect(ctx, "Fields edited on jira:"+in.Key)
	return "fields of " + in.Key + " updated", nil
}
