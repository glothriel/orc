package handlers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"orc/internal/core"
)

// ConflictsFile lists conflicted files for the agent resolving them.
const ConflictsFile = ".orc/conflicts.md"

// SyncBase merges origin/<from> (default: the manifest base) into the
// current branch.
type SyncBase struct {
	exec core.Exec
}

// NewSyncBase returns the git.sync-base handler.
func NewSyncBase(exec core.Exec) *SyncBase { return &SyncBase{exec: exec} }

type syncParams struct {
	From string `json:"from"`
}

// Handle merges the base: up-to-date, merged (committed) or conflict (left
// in the tree with .orc/conflicts.md).
func (s *SyncBase) Handle(ctx context.Context, job core.Job, ws core.WorkspaceDir, _ core.ProgressSink) (core.JobResult, error) {
	p, err := params[syncParams](job)
	if err != nil {
		return core.JobResult{}, err
	}
	repo, err := ws.Target()
	if err != nil {
		return core.JobResult{}, err
	}
	base := "origin/" + repo.Manifest.Base
	if p.From != "" {
		base = "origin/" + p.From
	}
	_, code, err := git(ctx, s.exec, repo.Path, "merge-base", "--is-ancestor", base, "HEAD")
	if err != nil {
		return core.JobResult{}, err
	}
	if code == 0 {
		return core.JobResult{Status: core.JobOK, Port: "up-to-date", Output: map[string]any{"conflicts": []any{}}}, nil
	}
	args := append(identity(ctx, s.exec, repo.Path), "merge", "--no-edit", base)
	out, code, err := git(ctx, s.exec, repo.Path, args...)
	if err != nil {
		return core.JobResult{}, err
	}
	if code == 0 {
		return core.JobResult{Status: core.JobOK, Port: "merged", Output: map[string]any{"conflicts": []any{}}}, nil
	}
	list, err := mustGit(ctx, s.exec, repo.Path, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return core.JobResult{}, err
	}
	if list == "" {
		return core.JobResult{}, fmt.Errorf("merge %s failed: %s", base, strings.TrimSpace(out))
	}
	files := strings.Split(list, "\n")
	var md strings.Builder
	fmt.Fprintf(&md, "# Merge conflicts with %s\n\n", base)
	conflicts := make([]any, len(files))
	for i, f := range files {
		fmt.Fprintf(&md, "- %s\n", f)
		conflicts[i] = f
	}
	path := filepath.Join(repo.Path, ConflictsFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return core.JobResult{}, fmt.Errorf("conflicts file: %w", err)
	}
	if err := os.WriteFile(path, []byte(md.String()), 0o644); err != nil {
		return core.JobResult{}, fmt.Errorf("conflicts file: %w", err)
	}
	return core.JobResult{Status: core.JobOK, Port: "conflict", Output: map[string]any{"conflicts": conflicts}}, nil
}
