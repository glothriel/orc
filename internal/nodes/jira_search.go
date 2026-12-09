package nodes

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"orc/internal/core"
)

const (
	jiraSearchDefaultLimit = 50
	jiraSearchMaxLimit     = 100
)

// JiraSearch searches Jira issues within plugins.jira.jql.
type JiraSearch struct{ issues JiraReader }

// NewJiraSearch returns the jira.search node type.
func NewJiraSearch(issues JiraReader) *JiraSearch { return &JiraSearch{issues: issues} }

// Ports returns done and failed.
func (*JiraSearch) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks jql, order, fields and limit.
func (*JiraSearch) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{
		{name: "jql", kind: kindString, required: true}, {name: "order", kind: kindString},
		{name: "fields", kind: kindStringList}, {name: "limit", kind: kindAny},
	})
	if v, ok := spec.Attrs["limit"]; ok {
		if s, isStr := v.(string); !isStr || !strings.Contains(s, "{{") {
			if _, err := parseLimit(v); err != nil {
				probs = append(probs, problem(spec, "limit", "%v", err))
			}
		}
	}
	if s, ok := spec.Attrs["order"].(string); ok && !strings.Contains(s, "{{") && !validJiraOrder(s) {
		probs = append(probs, problem(spec, "order", "attribute \"order\" must be one of updated, created, key"))
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

func validJiraOrder(s string) bool { return s == "updated" || s == "created" || s == "key" }

func parseLimit(v any) (int, error) {
	var n int
	switch t := v.(type) {
	case int:
		n = t
	case int64:
		n = int(t)
	case float64:
		n = int(t)
	case string:
		var err error
		if n, err = strconv.Atoi(strings.TrimSpace(t)); err != nil {
			return 0, fmt.Errorf("attribute \"limit\" must be a number from 1 to %d", jiraSearchMaxLimit)
		}
	default:
		return 0, fmt.Errorf("attribute \"limit\" must be a number from 1 to %d", jiraSearchMaxLimit)
	}
	if n < 1 || n > jiraSearchMaxLimit {
		return 0, fmt.Errorf("attribute \"limit\" must be a number from 1 to %d", jiraSearchMaxLimit)
	}
	return n, nil
}

// Execute runs (<plugins.jira.jql>) AND (<jql>) and outputs issues and
// truncated (more issues exist than limit).
func (n *JiraSearch) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	limit := jiraSearchDefaultLimit
	if v, ok := attrs["limit"]; ok {
		if limit, err = parseLimit(v); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
	}
	fields, _ := stringList(attrs["fields"])
	jql, order := str(attrs, "jql"), str(attrs, "order")
	if order != "" && !validJiraOrder(order) {
		return core.Outcome{}, fmt.Errorf("node %s: order %q: one of updated, created, key", spec.ID, order)
	}
	out, err := effect(ctx, x, spec, "search", func(ctx context.Context) (any, error) {
		page, err := n.issues.Search(ctx, jql, order, fields, limit)
		if err != nil {
			return nil, fmt.Errorf("search: %w", err)
		}
		if page.Issues == nil {
			page.Issues = []core.JiraIssueSummary{}
		}
		return map[string]any{"issues": page.Issues, "truncated": page.NextPageToken != ""}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
