package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"orc/internal/core"
)

// PullRequests creates, updates and merges pull requests.
type PullRequests struct{ c *Client }

// NewPullRequests returns the pull request boundary.
func NewPullRequests(c *Client) *PullRequests { return &PullRequests{c: c} }

// Ensure creates a pull request from spec.Head or updates the open one
// (title, body, base), then adds the labels.
func (p *PullRequests) Ensure(ctx context.Context, spec core.PullRequestSpec) (core.PullRequest, error) {
	owner, _, _ := strings.Cut(spec.Repo, "/")
	open, err := list[pull](ctx, p.c, fmt.Sprintf("/repos/%s/pulls?state=open&head=%s", spec.Repo, url.QueryEscape(owner+":"+spec.Head)))
	if err != nil {
		return core.PullRequest{}, err
	}
	var pr pull
	if len(open) > 0 {
		err = p.c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", spec.Repo, open[0].Number),
			map[string]any{"title": spec.Title, "body": spec.Body, "base": spec.Base}, &pr)
	} else {
		err = p.c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls", spec.Repo),
			map[string]any{"title": spec.Title, "body": spec.Body, "head": spec.Head, "base": spec.Base}, &pr)
	}
	if err != nil {
		return core.PullRequest{}, err
	}
	if len(spec.Labels) > 0 {
		if err := p.c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", spec.Repo, pr.Number),
			map[string]any{"labels": spec.Labels}, nil); err != nil {
			return core.PullRequest{}, err
		}
	}
	return core.PullRequest{Repo: spec.Repo, Number: pr.Number, URL: pr.HTMLURL}, nil
}

// Merge merges a pull request with a method (merge, squash, rebase); an
// already merged pull request is left as it is.
func (p *PullRequests) Merge(ctx context.Context, repo string, number int, method string) error {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	var pr pull
	if err := p.c.do(ctx, http.MethodGet, path, nil, &pr); err != nil {
		return err
	}
	if pr.Merged {
		return nil
	}
	return p.c.do(ctx, http.MethodPut, path+"/merge", map[string]any{"merge_method": method}, nil)
}

// Closers closes pull requests and issues.
type Closers struct{ c *Client }

// NewClosers returns the close boundary.
func NewClosers(c *Client) *Closers { return &Closers{c: c} }

// Close posts the comment (when not empty), then closes the pull request
// or issue; reason is sent for an issue only. A target that is already
// closed (a merged pull request included) is left as it is.
func (cl *Closers) Close(ctx context.Context, repo string, number int, comment, reason string) error {
	path := fmt.Sprintf("/repos/%s/issues/%d", repo, number)
	var is struct {
		State       string          `json:"state"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := cl.c.do(ctx, http.MethodGet, path, nil, &is); err != nil {
		return err
	}
	if is.State == "closed" {
		return nil
	}
	if comment != "" {
		if err := cl.c.do(ctx, http.MethodPost, path+"/comments", map[string]any{"body": comment}, nil); err != nil {
			return err
		}
	}
	body := map[string]any{"state": "closed"}
	if is.PullRequest == nil {
		body["state_reason"] = reason
	}
	return cl.c.do(ctx, http.MethodPatch, path, body, nil)
}

// Branches deletes the branches plugins.github.delete_branches allows.
type Branches struct {
	c       *Client
	allowed func(repo, branch string) bool
}

// NewBranches returns the branch boundary; allowed decides which
// branches may be deleted.
func NewBranches(c *Client, allowed func(repo, branch string) bool) *Branches {
	return &Branches{c: c, allowed: allowed}
}

// Delete refuses a branch that is not allowed (core.ErrInvalidInput),
// whether it exists or not, then deletes the ref. A branch that does not
// exist (404, or 422 "Reference does not exist") is left as it is.
func (b *Branches) Delete(ctx context.Context, repo, branch string) error {
	if b.allowed == nil || !b.allowed(repo, branch) {
		return fmt.Errorf("%w: branch %s of %s is not among plugins.github.delete_branches", core.ErrInvalidInput, branch, repo)
	}
	segs := strings.Split(branch, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	err := b.c.do(ctx, http.MethodDelete, fmt.Sprintf("/repos/%s/git/refs/heads/%s", repo, strings.Join(segs, "/")), nil, nil)
	var se *StatusError
	if errors.Is(err, core.ErrNotFound) || (errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity) {
		return nil
	}
	return err
}

// Comments writes idempotent comments on pull requests: the marker is
// kept in an HTML comment at the end of the body.
type Comments struct{ c *Client }

// NewComments returns the comment boundary.
func NewComments(c *Client) *Comments { return &Comments{c: c} }

// markerOpen starts the hidden tag that carries a marker in a body.
const markerOpen = "<!-- orc:"

// MarkerTag is how a marker is embedded in a comment body.
func MarkerTag(marker string) string { return markerOpen + marker + " -->" }

// hasMarkerTag reports whether a body carries an orc marker, i.e. was
// written by orc.
func hasMarkerTag(body string) bool { return strings.Contains(body, markerOpen) }

// Upsert writes the comment or updates the one carrying the marker.
func (cs *Comments) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	repo, n, err := splitTarget(spec.Target)
	if err != nil {
		return core.Comment{}, err
	}
	tag := MarkerTag(spec.Marker)
	body := spec.Body + "\n\n" + tag
	existing, err := list[issueComment](ctx, cs.c, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n))
	if err != nil {
		return core.Comment{}, err
	}
	var out issueComment
	for _, c := range existing {
		if !strings.Contains(c.Body, tag) {
			continue
		}
		if c.Body == body {
			return core.Comment{ID: fmt.Sprint(c.ID), URL: c.HTMLURL}, nil
		}
		if err := cs.c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/comments/%d", repo, c.ID), map[string]any{"body": body}, &out); err != nil {
			return core.Comment{}, err
		}
		return core.Comment{ID: fmt.Sprint(out.ID), URL: out.HTMLURL}, nil
	}
	if err := cs.c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), map[string]any{"body": body}, &out); err != nil {
		return core.Comment{}, err
	}
	return core.Comment{ID: fmt.Sprint(out.ID), URL: out.HTMLURL}, nil
}

// IssueLabels lists, adds and removes the labels of an issue or a pull
// request.
type IssueLabels struct{ c *Client }

// NewIssueLabels returns the issue label boundary.
func NewIssueLabels(c *Client) *IssueLabels { return &IssueLabels{c: c} }

type labelItem struct {
	Name string `json:"name"`
}

// List returns the label names; an unknown target wraps core.ErrNotFound.
func (l *IssueLabels) List(ctx context.Context, repo string, number int) ([]string, error) {
	items, err := list[labelItem](ctx, l.c, fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}
	return out, nil
}

// Add adds the labels; labels already present stay.
func (l *IssueLabels) Add(ctx context.Context, repo string, number int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	return l.c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number), map[string]any{"labels": labels}, nil)
}

// Remove removes the labels one by one; GitHub answers 404 for a label
// the target does not carry, which is ignored.
func (l *IssueLabels) Remove(ctx context.Context, repo string, number int, labels []string) error {
	for _, name := range labels {
		err := l.c.do(ctx, http.MethodDelete, fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo, number, url.PathEscape(name)), nil, nil)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}

// RepoFiles reads repositories and their files.
type RepoFiles struct{ c *Client }

// NewRepoFiles returns the repository file boundary.
func NewRepoFiles(c *Client) *RepoFiles { return &RepoFiles{c: c} }

// Repo returns the default branch and description of a repository; an
// unknown repository wraps core.ErrNotFound.
func (f *RepoFiles) Repo(ctx context.Context, repo string) (core.Repository, error) {
	var r repository
	if err := f.c.do(ctx, http.MethodGet, "/repos/"+repo, nil, &r); err != nil {
		return core.Repository{}, err
	}
	return core.Repository{DefaultBranch: r.DefaultBranch, Description: r.Description}, nil
}

// Read returns a file at a ref ("" = the default branch); a missing file
// wraps core.ErrNotFound.
func (f *RepoFiles) Read(ctx context.Context, repo, ref, path string) ([]byte, error) {
	p := fmt.Sprintf("/repos/%s/contents/%s", repo, strings.TrimLeft(path, "/"))
	if ref != "" {
		p += "?ref=" + url.QueryEscape(ref)
	}
	return f.c.raw(ctx, http.MethodGet, p, nil, "application/vnd.github.raw+json")
}

// SubjectLinks links github:org/repo#N subjects to their issue page (it
// redirects for pull requests).
type SubjectLinks struct{}

// SubjectLink returns the link of a github subject.
func (SubjectLinks) SubjectLink(subject string) (core.Link, bool) {
	ref, ok := strings.CutPrefix(subject, SourceName+":")
	if !ok {
		return core.Link{}, false
	}
	repo, num, ok := strings.Cut(ref, "#")
	if !ok || strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return core.Link{}, false
	}
	if n, err := strconv.Atoi(num); err != nil || n <= 0 {
		return core.Link{}, false
	}
	return core.Link{Label: repo + "#" + num, URL: "https://github.com/" + repo + "/issues/" + num, System: "github", Kind: core.LinkKindIssue}, true
}

// ReviewReplies posts replies into inline review threads of pull
// requests; the marker is kept in an HTML comment at the end of the body.
type ReviewReplies struct{ c *Client }

// NewReviewReplies returns the review reply boundary.
func NewReviewReplies(c *Client) *ReviewReplies { return &ReviewReplies{c: c} }

type reviewReplyPull struct {
	State  string `json:"state"`
	Locked bool   `json:"locked"`
}

// Reply posts the reply to the thread root of spec.CommentID, or returns
// the reply of the thread that carries the marker.
func (rr *ReviewReplies) Reply(ctx context.Context, spec core.ReviewReplySpec) (core.Comment, error) {
	repo, n, err := splitTarget(spec.Target)
	if err != nil {
		return core.Comment{}, err
	}
	comments, err := list[reviewReplyComment](ctx, rr.c, fmt.Sprintf("/repos/%s/pulls/%d/comments", repo, n))
	if err != nil {
		return core.Comment{}, err
	}
	tag := MarkerTag(spec.Marker)
	var target *reviewReplyComment
	for i, c := range comments {
		if c.ID == spec.CommentID {
			target = &comments[i]
		}
	}
	if target == nil {
		return core.Comment{}, fmt.Errorf("review comment %d is not on pull request %s#%d (unknown comment or one of another pull request): %w", spec.CommentID, repo, n, core.ErrNotFound)
	}
	root := target.ID
	if target.InReplyTo != 0 {
		root = target.InReplyTo
	}
	for _, c := range comments {
		if strings.Contains(c.Body, tag) && (c.ID == root || c.InReplyTo == root) {
			return core.Comment{ID: fmt.Sprint(c.ID), URL: c.HTMLURL}, nil
		}
	}
	var pr reviewReplyPull
	if err := rr.c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), nil, &pr); err != nil {
		return core.Comment{}, err
	}
	if pr.State != "open" {
		return core.Comment{}, fmt.Errorf("pull request %s#%d is %s: it takes no reply", repo, n, pr.State)
	}
	if pr.Locked {
		return core.Comment{}, fmt.Errorf("pull request %s#%d is locked: it takes no reply", repo, n)
	}
	var out reviewReplyComment
	path := fmt.Sprintf("/repos/%s/pulls/%d/comments/%d/replies", repo, n, root)
	if err := rr.c.do(ctx, http.MethodPost, path, map[string]any{"body": spec.Body + "\n\n" + tag}, &out); err != nil {
		return core.Comment{}, err
	}
	return core.Comment{ID: fmt.Sprint(out.ID), URL: out.HTMLURL}, nil
}

type reviewReplyComment struct {
	ID        int64  `json:"id"`
	InReplyTo int64  `json:"in_reply_to_id"`
	Body      string `json:"body"`
	HTMLURL   string `json:"html_url"`
}
