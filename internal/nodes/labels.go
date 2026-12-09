package nodes

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"orc/internal/core"
)

// GitHubLabels adds and removes labels on an issue or a pull request.
type GitHubLabels struct{ labels IssueLabels }

// NewGitHubLabels returns the github.labels node type.
func NewGitHubLabels(labels IssueLabels) *GitHubLabels { return &GitHubLabels{labels: labels} }

// Ports returns done and failed.
func (*GitHubLabels) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks issue/pr, add and remove.
func (*GitHubLabels) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "issue", kind: kindAny}, {name: "pr", kind: kindAny}, {name: "add", kind: kindAny}, {name: "remove", kind: kindAny}})
	_, hasIssue := spec.Attrs["issue"]
	_, hasPR := spec.Attrs["pr"]
	switch {
	case hasIssue && hasPR:
		probs = append(probs, problem(spec, "pr", "set exactly one of issue and pr, not both"))
	case !hasIssue && !hasPR:
		probs = append(probs, problem(spec, "", "missing required attribute: set one of issue or pr"))
	}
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
func (n *GitHubLabels) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	key := "issue"
	if _, ok := attrs[key]; !ok {
		key = "pr"
	}
	target := strings.TrimPrefix(str(attrs, key), "github:")
	repo, num, err := prTarget(target, str(ws, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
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
		return n.apply(ctx, repo, num, add, remove)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}

func (n *GitHubLabels) apply(ctx context.Context, repo string, num int, add, remove []string) (any, error) {
	ref := fmt.Sprintf("%s#%d", repo, num)
	current, err := n.labels.List(ctx, repo, num)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", ref, err)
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
	if len(drop) > 0 {
		if err := n.labels.Remove(ctx, repo, num, drop); err != nil {
			return nil, fmt.Errorf("remove labels from %s: %w", ref, err)
		}
	}
	var missing []string
	for _, l := range add {
		if !slices.Contains(current, l) && !slices.Contains(missing, l) {
			missing = append(missing, l)
		}
	}
	if len(missing) > 0 {
		if err := n.labels.Add(ctx, repo, num, missing); err != nil {
			return nil, fmt.Errorf("add labels to %s: %w", ref, err)
		}
	}
	final, err := n.labels.List(ctx, repo, num)
	if err != nil {
		return nil, fmt.Errorf("labels of %s: %w", ref, err)
	}
	if final == nil {
		final = []string{}
	}
	return map[string]any{"labels": final}, nil
}
