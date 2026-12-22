package nodes

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"orc/internal/core"
)

//go:generate go tool mockgen -source=integration.go -destination=mocks/integration.go -package=mocks

// PullRequests creates, updates and merges pull requests (github.pr,
// github.merge).
type PullRequests interface {
	// Ensure creates a pull request from spec.Head or updates the open one.
	Ensure(ctx context.Context, spec core.PullRequestSpec) (core.PullRequest, error)
	// Merge merges; an already merged pull request is not an error.
	Merge(ctx context.Context, repo string, number int, method string) error
}

// Closer closes a pull request or an issue (github.close).
type Closer interface {
	// Close posts comment (when not empty), then closes the target; reason
	// (completed, not_planned) applies to an issue only. A target already
	// closed, or a merged pull request, is left as it is and gets no comment.
	Close(ctx context.Context, repo string, number int, comment, reason string) error
}

// WorkflowRuns starts GitHub workflow runs and reads them
// (github.workflow_dispatch).
type WorkflowRuns interface {
	// Dispatch starts the GitHub workflow (a file name or numeric id) at ref
	// ("" = the default branch) with inputs and returns the GitHub workflow
	// run it started. dispatchID identifies the call for a boundary that
	// cannot get the run from GitHub's answer; a replay with the same
	// dispatchID does not start a second one. A repository outside
	// plugins.github.repos wraps core.ErrInvalidInput.
	Dispatch(ctx context.Context, repo, workflow, ref string, inputs map[string]string, dispatchID string) (core.GitHubWorkflowRun, error)
}

// WorkflowRunLogReader reads the logs of GitHub workflow runs
// (github.workflow_run_logs).
type WorkflowRunLogReader interface {
	// Logs returns the logs of the jobs of one GitHub workflow run, with
	// the jobs: every job, or only the failed ones, or the one job (id or
	// name). A repository outside plugins.github.repos wraps
	// core.ErrInvalidInput, a missing run or expired logs core.ErrNotFound.
	Logs(ctx context.Context, repo string, run int64, job string, failedOnly bool) (core.WorkflowRunLogs, error)
}

// Branches deletes branches (github.branch.delete).
type Branches interface {
	// Delete deletes the branch of the repository; a branch that does not
	// exist is not an error. A branch the CP does not allow to push is
	// refused (core.ErrInvalidInput) before anything is sent.
	Delete(ctx context.Context, repo, branch string) error
}

// Reactions swaps emoji reactions of the bot on a message (slack.react).
type Reactions interface {
	// React removes the reaction remove, then adds add; either may be empty.
	// Idempotent: adding a reaction already there and removing one that is
	// not there are not errors. An unknown message wraps core.ErrNotFound.
	React(ctx context.Context, message, remove, add string) error
}

// Comments writes comments idempotently by marker (github.comment,
// jira.comment).
type Comments interface {
	Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error)
}

// ReviewReplies posts replies into inline review threads (github.review_reply).
type ReviewReplies interface {
	// Reply posts the reply to the thread of spec.CommentID, or returns the
	// reply already carrying spec.Marker. An unknown comment, a comment of
	// another pull request and a closed or locked pull request are errors;
	// the first wraps core.ErrNotFound.
	Reply(ctx context.Context, spec core.ReviewReplySpec) (core.Comment, error)
}

// IssueLabels lists, adds and removes the labels of an issue or a pull
// request (github.labels).
type IssueLabels interface {
	// List returns the label names; an unknown target wraps
	// core.ErrNotFound.
	List(ctx context.Context, repo string, number int) ([]string, error)
	// Add adds labels; a label already present is not an error.
	Add(ctx context.Context, repo string, number int, labels []string) error
	// Remove removes labels; a label not present is not an error.
	Remove(ctx context.Context, repo string, number int, labels []string) error
}

// JiraIssues reads and writes the labels and fields of a Jira issue
// (jira.labels, jira.fields).
type JiraIssues interface {
	// Labels returns the labels of the issue; an unknown issue is an error.
	Labels(ctx context.Context, key string) ([]string, error)
	// UpdateLabels removes and adds labels in one change; an empty change
	// sends nothing.
	UpdateLabels(ctx context.Context, key string, add, remove []string) error
	// SetFields sets fields by ID or unique name, with no allow-list.
	SetFields(ctx context.Context, key string, fields map[string]any) error
}

// JiraReader reads Jira issues within the scope plugins.jira.jql
// (jira.issue, jira.search).
type JiraReader interface {
	// Issue reads an issue with the requested fields (names or ids); an
	// unknown issue, or one outside the configured scope, wraps
	// core.ErrNotFound.
	Issue(ctx context.Context, key string, fields []string) (core.JiraIssueDetail, error)
	// Comments returns up to limit comments of an issue (oldest first) and
	// their total count.
	Comments(ctx context.Context, key string, limit int) ([]core.JiraIssueComment, int, error)
	// Search runs jql within the configured scope; order is "" or one of
	// updated, created, key; fields are field ids.
	Search(ctx context.Context, jql, order string, fields []string, limit int) (core.JiraSearchPage, error)
}

// FeedReader reads the items of a configured feed (feed.items).
type FeedReader interface {
	// Items fetches the feed live and returns the items matching the query,
	// newest first, at most q.Limit; an unknown feed or a failed fetch is an
	// error.
	Items(ctx context.Context, q core.FeedQuery) (core.FeedPage, error)
}

// RepoFiles reads repositories and their files (manifests).
type RepoFiles interface {
	// Repo returns the repository's default branch and description; an
	// unknown repository wraps core.ErrNotFound.
	Repo(ctx context.Context, repo string) (core.Repository, error)
	// Read returns a file at ref ("" = default branch); a missing file
	// wraps core.ErrNotFound.
	Read(ctx context.Context, repo, ref, path string) ([]byte, error)
}

// ManifestParser parses .orc/repo.yaml (dsl.ParseManifest in the
// composition root; nodes may not import YAML).
type ManifestParser func(src []byte) (core.RepoManifest, error)

// ManifestPath is the repository manifest.
const ManifestPath = ".orc/repo.yaml"

// renderAttrs renders the type-specific attributes and the merged
// workspace (workflow default + node override) in <prefix>/render.
func renderAttrs(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (map[string]any, map[string]any, error) {
	ws := mergeWorkspace(x.Workflow.Workspace, spec.Workspace)
	var out struct {
		Attrs     map[string]any `json:"attrs"`
		Workspace map[string]any `json:"workspace"`
	}
	if err := x.Durable.Step(ctx, x.Prefix+"/render", func(ctx context.Context) (any, error) {
		v, err := x.Eval.Render(ctx, x.Env, map[string]any{"attrs": spec.Attrs, "workspace": ws})
		if err != nil {
			return nil, fmt.Errorf("render: %w", err)
		}
		return v, nil
	}, &out); err != nil {
		return nil, nil, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if out.Attrs == nil {
		out.Attrs = map[string]any{}
	}
	if out.Workspace == nil {
		out.Workspace = map[string]any{}
	}
	return out.Attrs, out.Workspace, nil
}

// effect runs a side effect in the durable step <prefix>/<name> and
// returns its JSON result.
func effect(ctx context.Context, x core.ExecContext, spec core.NodeSpec, name string, fn core.StepFunc) (map[string]any, error) {
	var out map[string]any
	if err := x.Durable.Step(ctx, x.Prefix+"/"+name, fn, &out); err != nil {
		return nil, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// marker identifies the comment of one node run.
func marker(x core.ExecContext) string {
	return core.NodeRunID(x.WorkflowRun.WorkflowRunID, x.Node, x.Number)
}

// banner prefixes a comment body with the role it is written as.
func banner(as, body string) string {
	if as == "" {
		return body
	}
	return fmt.Sprintf("> **orc** · %s\n\n%s", as, body)
}

func str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// prTarget resolves "org/repo#12", "#12" or 12 against the workspace repo.
func prTarget(v any, wsRepo string) (string, int, error) {
	s := strings.TrimPrefix(str(map[string]any{"v": v}, "v"), "#")
	repo, num, ok := strings.Cut(s, "#")
	if !ok {
		repo, num = wsRepo, s
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 || repo == "" {
		return "", 0, fmt.Errorf("pull request %v: expected org/repo#N or a number with workspace.repo", v)
	}
	return repo, n, nil
}

// manifest reads and parses the manifest of a repository: the central
// manifest first (nil central: none), then the repository's file; a
// missing file is the empty manifest. An empty base is the repository's
// default branch, an empty description the repository's description.
func manifest(ctx context.Context, files RepoFiles, central core.CentralManifests, parse ManifestParser, repo string) (core.RepoManifest, error) {
	m := core.RepoManifest{}
	var src []byte
	found := false
	if central != nil {
		var err error
		if src, found, err = central.Read(ctx, repo); err != nil {
			return m, fmt.Errorf("central manifest of %s: %w", repo, err)
		}
	}
	if !found {
		var err error
		src, err = files.Read(ctx, repo, "", ManifestPath)
		switch {
		case errors.Is(err, core.ErrNotFound):
		case err != nil:
			return m, fmt.Errorf("manifest of %s: %w", repo, err)
		default:
			found = true
		}
	}
	if found {
		var err error
		if m, err = parse(src); err != nil {
			return m, fmt.Errorf("manifest of %s: %w", repo, err)
		}
	}
	m.Repo = repo
	if m.Base == "" || m.Description == "" {
		r, err := files.Repo(ctx, repo)
		if err != nil {
			return m, fmt.Errorf("repository %s: %w", repo, err)
		}
		m.Base, m.Description = first(m.Base, r.DefaultBranch), first(m.Description, r.Description)
	}
	return m, nil
}

// subjectID strips the source prefix of a workflow run subject
// ("jira:ABC-1" -> "ABC-1").
func subjectID(subject, source string) string {
	id, ok := strings.CutPrefix(subject, source+":")
	if !ok {
		return ""
	}
	return id
}
