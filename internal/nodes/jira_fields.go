package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// JiraFields sets fields of a Jira issue.
type JiraFields struct {
	def    core.NodeDef
	issues JiraIssues
}

// NewJiraFields returns the jira.fields node type.
func NewJiraFields(def core.NodeDef, issues JiraIssues) *JiraFields {
	return &JiraFields{def: def, issues: issues}
}

// Ports returns the declared ports.
func (n *JiraFields) Ports(core.NodeSpec) []string { return portNames(n.def) }

// Validate checks issue and fields.
func (n *JiraFields) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	if v, ok := spec.Attrs["fields"]; ok {
		if m, isMap := v.(map[string]any); !isMap || len(m) == 0 {
			probs = append(probs, problem(spec, "fields", "attribute \"fields\" must be a non-empty map of field ID or name to value"))
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute sets the fields (by ID or unique name) and outputs them.
func (n *JiraFields) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	issue, err := jiraIssue(attrs, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	fields, ok := attrs["fields"].(map[string]any)
	if !ok || len(fields) == 0 {
		return core.Outcome{}, fmt.Errorf("node %s: fields must render to a non-empty map", spec.ID)
	}
	out, err := effect(ctx, x, spec, "fields", func(ctx context.Context) (any, error) {
		if err := n.issues.SetFields(ctx, issue, fields); err != nil {
			return nil, fmt.Errorf("set fields of %s: %w", issue, err)
		}
		return map[string]any{"fields": fields}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
