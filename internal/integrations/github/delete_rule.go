package github

import (
	"fmt"
	"path"
	"strings"

	"orc/internal/core"
)

// checkDeleteBranches validates plugins.github.delete_branches entries: a
// branch name, or prefix/* (never a bare *).
func checkDeleteBranches(patterns []string) error {
	for _, p := range patterns {
		prefix, wild := strings.CutSuffix(p, "*")
		if p == "" || strings.Contains(prefix, "*") || (wild && (prefix == "" || prefix == "/" || !strings.HasSuffix(prefix, "/"))) {
			return fmt.Errorf("%w: branch %q: expected a branch name or prefix/*", core.ErrInvalidInput, p)
		}
	}
	return nil
}

// deleteRule decides which branches github.branch.delete may delete: those
// of delete_branches, in a repository of repos. Empty delete_branches
// allows none.
func deleteRule(repos, branches []string) func(repo, branch string) bool {
	return func(repo, branch string) bool {
		repo = strings.ToLower(repo)
		inRepos := false
		for _, p := range repos {
			if ok, _ := path.Match(strings.ToLower(p), repo); ok {
				inRepos = true
				break
			}
		}
		if !inRepos {
			return false
		}
		for _, p := range branches {
			if prefix, wild := strings.CutSuffix(p, "*"); wild {
				if len(branch) > len(prefix) && strings.HasPrefix(branch, prefix) {
					return true
				}
			} else if p == branch {
				return true
			}
		}
		return false
	}
}
