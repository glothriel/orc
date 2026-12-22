package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"orc/internal/core"
)

// maxToolLimit is the most issues or comments one tool call returns.
const maxToolLimit = 50

type readTool struct {
	client *Client
}

var _ core.Tool = readTool{}

// Name is the name in `tools`.
func (readTool) Name() string { return ReadTool }

type readParams struct {
	JQL string `json:"jql"`
}

// MCPTools returns the read tools, scoped to the jql of the grant.
func (c readTool) MCPTools(params json.RawMessage) ([]core.MCPTool, error) {
	if err := checkParams(ReadTool, readParamKeys(), params); err != nil {
		return nil, err
	}
	var p readParams
	if err := json.Unmarshal(bytes.TrimSpace(params), &p); err != nil {
		return nil, fmt.Errorf("jira.read: parameters: %w", err)
	}
	p.JQL = strings.TrimSpace(p.JQL)
	if p.JQL == "" {
		return nil, errors.New("jira.read: parameter jql is required")
	}
	if err := checkJQL(p.JQL); err != nil {
		return nil, fmt.Errorf("jira.read: parameter jql: %w", err)
	}
	t := &readTools{client: c.client, scope: p.JQL}
	return []core.MCPTool{
		{
			Name: "jira_search",
			Description: "Searches Jira issues with JQL, within the scope granted to you. Returns key, summary, status, labels and updated " +
				"of each issue, plus the requested fields (ids). Pass the returned nextPageToken as page_token for the next page.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"jql":{"type":"string","description":"JQL, without ORDER BY (use order)"},` +
				`"order":{"type":"string","enum":["updated","created","key"]},` +
				`"fields":{"type":"array","items":{"type":"string"},"description":"extra field ids"},` +
				`"limit":{"type":"integer","minimum":1,"maximum":50},` +
				`"page_token":{"type":"string"}},"additionalProperties":false}`),
			Call: t.search,
		},
		{
			Name: "jira_get_issue",
			Description: "Reads one issue within your scope: summary, description as text, status, type, priority, labels, components, " +
				"fix versions, assignee, reporter, parent, subtasks, links, created, updated; empty fields are left out. " +
				"Optional fields: names or ids of more fields.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"key":{"type":"string","description":"issue key, like PROJ-123"},` +
				`"fields":{"type":"array","items":{"type":"string"},"description":"extra field names or ids"}},` +
				`"required":["key"],"additionalProperties":false}`),
			Call: t.getIssue,
		},
		{
			Name: "jira_get_comments",
			Description: "Reads the comments of one issue within your scope: author, created, text; orc is true for comments written by orc. " +
				"Paged with start and limit.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"key":{"type":"string","description":"issue key, like PROJ-123"},` +
				`"start":{"type":"integer","minimum":0},` +
				`"limit":{"type":"integer","minimum":1,"maximum":50}},` +
				`"required":["key"],"additionalProperties":false}`),
			Call: t.getComments,
		},
	}, nil
}

type readTools struct {
	client *Client
	scope  string
}

func decodeArgs(args json.RawMessage, v any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

func clampLimit(n int) int {
	if n <= 0 || n > maxToolLimit {
		return maxToolLimit
	}
	return n
}

func (t *readTools) search(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		JQL       string   `json:"jql"`
		Order     string   `json:"order"`
		Fields    []string `json:"fields"`
		Limit     int      `json:"limit"`
		PageToken string   `json:"page_token"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	page, err := t.client.Search(ctx, t.scope, in.JQL, in.Order, in.Fields, clampLimit(in.Limit), in.PageToken)
	if err != nil {
		return "", err
	}
	return CapJSON(page, MaxAnswerBytes)
}

func (t *readTools) getIssue(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key    string   `json:"key"`
		Fields []string `json:"fields"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	issue, err := t.client.Issue(ctx, t.scope, in.Key, in.Fields)
	if err != nil {
		return "", err
	}
	return CapJSON(issue, MaxAnswerBytes)
}

func (t *readTools) getComments(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Key   string `json:"key"`
		Start int    `json:"start"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return "", err
	}
	comments, total, err := t.client.Comments(ctx, t.scope, in.Key, in.Start, clampLimit(in.Limit))
	if err != nil {
		return "", err
	}
	return CapJSON(map[string]any{"total": total, "start": max(in.Start, 0), "comments": comments}, MaxAnswerBytes)
}

// Proxies is the proxy the read tools call.
func (readTool) Proxies() []string { return []string{ProxyName} }
