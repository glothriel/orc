package nodes

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"orc/internal/core"
)

// jiraIssue resolves the issue attribute, defaulting to the jira:KEY
// subject of the workflow run.
func jiraIssue(attrs map[string]any, x core.ExecContext, spec core.NodeSpec) (string, error) {
	issue := strings.TrimPrefix(str(attrs, "issue"), "jira:")
	if issue == "" {
		issue = subjectID(x.WorkflowRun.Subject, "jira")
	}
	if issue == "" {
		return "", fmt.Errorf("node %s: no issue (set issue or start the workflow run with a jira:KEY subject)", spec.ID)
	}
	return issue, nil
}

// JiraLabels removes, then adds, labels of a Jira issue.
type JiraLabels struct{ issues JiraIssues }

// NewJiraLabels returns the jira.labels node type.
func NewJiraLabels(issues JiraIssues) *JiraLabels { return &JiraLabels{issues: issues} }

// Ports returns done and failed.
func (*JiraLabels) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks issue, add and remove.
func (*JiraLabels) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "issue", kind: kindString}, {name: "add", kind: kindAny}, {name: "remove", kind: kindAny}})
	_, hasAdd := spec.Attrs["add"]
	_, hasRemove := spec.Attrs["remove"]
	if !hasAdd && !hasRemove {
		probs = append(probs, problem(spec, "", "set at least one of add and remove"))
	}
	for _, name := range []string{"add", "remove"} {
		v, ok := spec.Attrs[name]
		if !ok {
			continue
		}
		list, ok := stringOrList(v)
		if !ok {
			probs = append(probs, problem(spec, name, "attribute %q must be a string or a list of strings", name))
			continue
		}
		if name != "remove" {
			continue
		}
		for _, l := range list {
			if i := strings.Index(l, "*"); i >= 0 && i != len(l)-1 {
				probs = append(probs, problem(spec, name, "remove entry %q: * is only allowed as the last character", l))
			}
		}
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute removes, then adds, the labels and outputs the final label set.
func (n *JiraLabels) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	issue, err := jiraIssue(attrs, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	var add, remove []string
	for name, dst := range map[string]*[]string{"add": &add, "remove": &remove} {
		v, ok := attrs[name]
		if !ok || v == nil {
			continue
		}
		list, ok := stringOrList(v)
		if !ok {
			return core.Outcome{}, fmt.Errorf("node %s: %s must render to a string or a list of strings", spec.ID, name)
		}
		*dst = list
	}
	out, err := effect(ctx, x, spec, "labels", func(ctx context.Context) (any, error) {
		return n.apply(ctx, issue, add, remove)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

func (n *JiraLabels) apply(ctx context.Context, issue string, add, remove []string) (any, error) {
	current, err := n.issues.Labels(ctx, issue)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", issue, err)
	}
	var drop []string
	for _, l := range current {
		if slices.Contains(add, l) {
			continue
		}
		for _, r := range remove {
			if p, prefix := strings.CutSuffix(r, "*"); (prefix && strings.HasPrefix(l, p)) || (!prefix && l == r) {
				drop = append(drop, l)
				break
			}
		}
	}
	var missing []string
	for _, l := range add {
		if !slices.Contains(current, l) && !slices.Contains(missing, l) {
			missing = append(missing, l)
		}
	}
	if err := n.issues.UpdateLabels(ctx, issue, missing, drop); err != nil {
		return nil, fmt.Errorf("update labels of %s: %w", issue, err)
	}
	final, err := n.issues.Labels(ctx, issue)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", issue, err)
	}
	if final == nil {
		final = []string{}
	}
	return map[string]any{"labels": final}, nil
}
