package core

import (
	"fmt"
	"strings"
)

// A repository pattern is a repository (org/name) or org/* for every
// repository of an organization. GitHub names are case-insensitive.

// MatchRepo reports whether repo (org/name) matches pattern.
func MatchRepo(pattern, repo string) bool {
	if org, ok := strings.CutSuffix(pattern, "/*"); ok {
		repoOrg, name, found := strings.Cut(repo, "/")
		return found && name != "" && strings.EqualFold(org, repoOrg)
	}
	return strings.EqualFold(pattern, repo)
}

// MatchAnyRepo reports whether repo matches one of patterns.
func MatchAnyRepo(patterns []string, repo string) bool {
	for _, p := range patterns {
		if MatchRepo(p, repo) {
			return true
		}
	}
	return false
}

// CheckRepoPattern reports an error unless p is org/name or org/*.
func CheckRepoPattern(p string) error {
	org, name, ok := strings.Cut(p, "/")
	if !ok || org == "" || name == "" || strings.Contains(name, "/") || strings.Contains(org, "*") ||
		(strings.Contains(name, "*") && name != "*") {
		return fmt.Errorf("repository %q: expected org/name or org/*", p)
	}
	return nil
}
