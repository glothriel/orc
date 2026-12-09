package nodes

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// GitHubComment comments on a pull request, idempotently per node run.
type GitHubComment struct{ comments Comments }

// NewGitHubComment returns the github.comment node type.
func NewGitHubComment(comments Comments) *GitHubComment { return &GitHubComment{comments: comments} }

// Ports returns done and failed.
func (*GitHubComment) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// OutputLink names the url output as the comment link.
func (*GitHubComment) OutputLink(core.NodeSpec) (string, core.Link, bool) {
	return "url", core.Link{Label: "Comment", System: "github", Kind: core.LinkKindComment}, true
}

// Validate checks target, as and body.
func (*GitHubComment) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "target", kind: kindAny, required: true}, {name: "as", kind: kindString}, {name: "body", kind: kindString, required: true}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute writes the comment on target (org/repo#N, or a pull request
// number in the workspace repo) with the role banner of as.
func (n *GitHubComment) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, num, err := prTarget(attrs["target"], str(ws, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	return writeComment(ctx, x, spec, n.comments, fmt.Sprintf("%s#%d", repo, num), banner(str(attrs, "as"), str(attrs, "body")))
}

// JiraComment comments on a Jira issue, idempotently per node run.
type JiraComment struct{ comments Comments }

// NewJiraComment returns the jira.comment node type.
func NewJiraComment(comments Comments) *JiraComment { return &JiraComment{comments: comments} }

// Ports returns done and failed.
func (*JiraComment) Ports(core.NodeSpec) []string { return []string{PortDone, PortFailed} }

// Validate checks issue, as and body.
func (*JiraComment) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "issue", kind: kindString}, {name: "as", kind: kindString}, {name: "body", kind: kindString, required: true}})
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute writes the comment on issue (default: the jira:KEY subject of
// the workflow run) with the role banner of as.
func (n *JiraComment) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, _, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	issue := first(str(attrs, "issue"), subjectID(x.WorkflowRun.Subject, "jira"))
	if issue == "" {
		return core.Outcome{}, fmt.Errorf("node %s: no issue (set issue or start the workflow run with a jira:KEY subject)", spec.ID)
	}
	return writeComment(ctx, x, spec, n.comments, issue, banner(str(attrs, "as"), str(attrs, "body")))
}

func writeComment(ctx context.Context, x core.ExecContext, spec core.NodeSpec, comments Comments, target, body string) (core.Outcome, error) {
	c := core.CommentSpec{Target: target, Marker: marker(x), Body: body}
	out, err := effect(ctx, x, spec, "comment", func(ctx context.Context) (any, error) {
		res, err := comments.Upsert(ctx, c)
		if err != nil {
			return nil, fmt.Errorf("comment on %s: %w", target, err)
		}
		return map[string]any{"url": res.URL, "id": res.ID}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
