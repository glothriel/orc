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

// Branches deletes branches (github.branch.delete).
type Branches interface {
	// Delete deletes the branch of the repository; a branch that does not
	// exist is not an error. A branch the CP does not allow to push is
	// refused (core.ErrInvalidInput) before anything is sent.
	Delete(ctx context.Context, repo, branch string) error
}

// Comments writes comments idempotently by marker (github.comment,
// jira.comment).
type Comments interface {
	Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error)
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

// onlyWritableRepo returns the only writable repository of a rendered
// workspace: repo/branch/from counts as one repository next to every entry
// of repos. Leniently: string entries and a top-level mode: read-only are
// read-only, malformed entries are skipped, a missing branch is allowed,
// the same repository twice counts once. With none or several writable
// repositories there is no default.
func onlyWritableRepo(ws map[string]any) (core.RepoRef, bool) {
	if ws["mode"] == "read-only" {
		return core.RepoRef{}, false
	}
	var found []core.RepoRef
	add := func(r core.RepoRef) {
		for _, f := range found {
			if f.Repo == r.Repo {
				return
			}
		}
		found = append(found, r)
	}
	if repo, ok := ws["repo"].(string); ok && repo != "" {
		branch, _ := ws["branch"].(string)
		from, _ := ws["from"].(string)
		add(core.RepoRef{Repo: repo, Branch: branch, From: from})
	}
	list, _ := ws["repos"].([]any)
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		var ref core.RepoRef
		valid := true
		for k, val := range m {
			s, ok := val.(string)
			if !ok {
				valid = false
				break
			}
			switch k {
			case "repo":
				ref.Repo = s
			case "branch":
				ref.Branch = s
			case "from":
				ref.From = s
			case "mode":
				if s != "read-only" {
					valid = false
				}
				ref.ReadOnly = true
			default:
				valid = false
			}
		}
		if valid && ref.Repo != "" && !ref.ReadOnly {
			add(ref)
		}
	}
	if len(found) != 1 {
		return core.RepoRef{}, false
	}
	return found[0], true
}

// prTarget resolves "org/repo#12", "#12" or 12 against wsRepo, the only
// writable repository of the workspace.
func prTarget(v any, wsRepo string) (string, int, error) {
	s := strings.TrimPrefix(str(map[string]any{"v": v}, "v"), "#")
	repo, num, ok := strings.Cut(s, "#")
	if !ok {
		repo, num = wsRepo, s
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 || repo == "" {
		return "", 0, fmt.Errorf("pull request %v: expected org/repo#N or a number with the workspace's only writable repository", v)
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

// wsDefault is the only writable repository of the workspace, or the zero
// RepoRef.
func wsDefault(ws map[string]any) core.RepoRef {
	r, _ := onlyWritableRepo(ws)
	return r
}
