package nodes

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"orc/internal/core"
)

// GitHubReviewReply replies in an inline review thread of a pull request,
// idempotently per node run.
type GitHubReviewReply struct {
	def     core.NodeDef
	replies ReviewReplies
}

// NewGitHubReviewReply returns the github.review_reply node type.
func NewGitHubReviewReply(def core.NodeDef, replies ReviewReplies) *GitHubReviewReply {
	return &GitHubReviewReply{def: def, replies: replies}
}

// Ports returns the declared ports.
func (n *GitHubReviewReply) Ports(core.NodeSpec) []string { return portNames(n.def) }

// OutputLink names the url output as the comment link.
func (*GitHubReviewReply) OutputLink(core.NodeSpec) (string, core.Link, bool) {
	return "url", core.Link{Label: "Comment", System: "github", Kind: core.LinkKindComment}, true
}

// Validate checks target, comment_id, as and body.
func (n *GitHubReviewReply) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, n.def.Keys)
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute posts the reply to the thread of comment_id on target
// (org/repo#N, or a pull request number in the workspace repo) with the
// role banner of as.
func (n *GitHubReviewReply) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	attrs, ws, err := renderAttrs(ctx, x, spec)
	if err != nil {
		return core.Outcome{}, err
	}
	repo, num, err := prTarget(attrs["target"], str(ws, "repo"))
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	id, err := strconv.ParseInt(strings.TrimSpace(str(attrs, "comment_id")), 10, 64)
	if err != nil || id <= 0 {
		return core.Outcome{}, fmt.Errorf("node %s: comment_id %v: expected a review comment id (a number)", spec.ID, attrs["comment_id"])
	}
	body := strings.TrimSpace(str(attrs, "body"))
	if body == "" {
		return core.Outcome{}, fmt.Errorf("node %s: body is empty after rendering", spec.ID)
	}
	target := fmt.Sprintf("%s#%d", repo, num)
	r := core.ReviewReplySpec{Target: target, CommentID: id, Marker: marker(x), Body: banner(str(attrs, "as"), body)}
	out, err := effect(ctx, x, spec, "review_reply", func(ctx context.Context) (any, error) {
		res, err := n.replies.Reply(ctx, r)
		if err != nil {
			return nil, fmt.Errorf("reply to review comment %d on %s: %w", id, target, err)
		}
		return map[string]any{"url": res.URL, "id": res.ID}, nil
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
