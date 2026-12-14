package nodes

import (
	"context"
	"encoding/json"
	"fmt"

	"orc/internal/core"
)

// jiraCommentLimit is the most comments jira.issue outputs.
const jiraCommentLimit = 100

// JiraIssue reads a Jira issue.
type JiraIssue struct {
	def    core.NodeDef
	issues JiraReader
}

// NewJiraIssue returns the jira.issue node type.
func NewJiraIssue(def core.NodeDef, issues JiraReader) *JiraIssue {
	return &JiraIssue{def: def, issues: issues}
}

// Ports returns the declared ports.
func (n *JiraIssue) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks issue and fields.
func (n *JiraIssue) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute reads the issue within plugins.jira.jql and outputs the fixed set,
// the requested fields and the comments.
func (n *JiraIssue) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	issue, err := jiraIssue(attrs, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	fields, _ := stringList(attrs["fields"])
	out, err := effect(ctx, x, spec, "issue", func(ctx context.Context) (any, error) {
		d, err := n.issues.Issue(ctx, issue, fields)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", issue, err)
		}
		comments, total, err := n.issues.Comments(ctx, issue, jiraCommentLimit)
		if err != nil {
			return nil, fmt.Errorf("read comments of %s: %w", issue, err)
		}
		m, err := toMap(d)
		if err != nil {
			return nil, err
		}
		if comments == nil {
			comments = []core.JiraIssueComment{}
		}
		m["comments"] = comments
		m["comments_total"] = total
		return m, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

// toMap converts a value to a JSON object.
func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return m, nil
}
