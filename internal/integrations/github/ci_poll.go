package github

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// runLookback is how long before the cursor the poller lists workflow
// runs: a job on a GitHub-hosted runner runs at most 6 hours, so a run
// that changes after the cursor was created within that window.
const runLookback = 6 * time.Hour

// ciChanged returns the open pull requests of the configured repositories
// whose GitHub Actions runs changed since from. A run does not update its
// pull request, so the search for updated pull requests misses it; only
// repositories with an open pull request are asked for their runs.
func (s *Source) ciChanged(ctx context.Context, from time.Time) ([]core.EntityRef, error) {
	open, err := s.openPRs(ctx)
	if err != nil {
		return nil, err
	}
	repos := make([]string, 0, len(open))
	for repo := range open {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	var refs []core.EntityRef
	for _, repo := range repos {
		runs, err := changedRuns(ctx, s.c, repo, from)
		if err != nil {
			return nil, err
		}
		numbers, err := runPRs(ctx, s.c, repo, runs)
		if err != nil {
			return nil, err
		}
		for _, n := range numbers {
			if open[repo][n] {
				refs = append(refs, prRef(repo, n))
			}
		}
	}
	return refs, nil
}

// openPRs returns the numbers of the open pull requests of every
// configured repository that has one, found by one search over all scopes
// (GitHub ORs repo: and org: qualifiers), which spares the search rate
// limit.
func (s *Source) openPRs(ctx context.Context) (map[string]map[int]bool, error) {
	scopes := searchScopes(s.cfg.Repos)
	open := map[string]map[int]bool{}
	if len(scopes) == 0 {
		return open, nil
	}
	found, err := s.search(ctx, "is:pr is:open "+strings.Join(scopes, " "))
	if err != nil {
		return nil, err
	}
	for _, f := range found {
		if !core.MatchAnyRepo(s.cfg.Repos, f.repo) {
			continue
		}
		if open[f.repo] == nil {
			open[f.repo] = map[int]bool{}
		}
		open[f.repo][f.number] = true
	}
	return open, nil
}

// changedRuns lists the workflow runs of repo, in any status, created
// since from minus runLookback and updated since from.
func changedRuns(ctx context.Context, c *Client, repo string, from time.Time) ([]workflowRun, error) {
	created := ">=" + from.Add(-runLookback).UTC().Format(time.RFC3339)
	runs, err := listRuns(ctx, c, fmt.Sprintf("/repos/%s/actions/runs?created=%s", repo, url.QueryEscape(created)))
	if err != nil {
		return nil, err
	}
	var out []workflowRun
	for _, r := range runs {
		if !r.UpdatedAt.Before(from) {
			out = append(out, r)
		}
	}
	return out, nil
}

// runPRs returns the sorted, distinct pull request numbers of runs in
// repo: those a run lists, or, when it lists none (a pull request from a
// fork, some push runs), the pull requests of its head commit, asked once
// per commit.
func runPRs(ctx context.Context, c *Client, repo string, runs []workflowRun) ([]int, error) {
	seen := map[int]bool{}
	bySHA := map[string][]int{}
	for _, r := range runs {
		numbers := make([]int, 0, len(r.PullRequests))
		for _, p := range r.PullRequests {
			numbers = append(numbers, p.Number)
		}
		if len(numbers) == 0 && r.HeadSHA != "" {
			var err error
			numbers, err = commitPRs(ctx, c, repo, r.HeadSHA, bySHA)
			if err != nil {
				return nil, err
			}
		}
		for _, n := range numbers {
			seen[n] = true
		}
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out, nil
}

// commitPRs returns the numbers of the pull requests of commit sha in
// repo, remembered in cache for the rest of the pass.
func commitPRs(ctx context.Context, c *Client, repo, sha string, cache map[string][]int) ([]int, error) {
	if numbers, ok := cache[sha]; ok {
		return numbers, nil
	}
	pulls, err := list[pull](ctx, c, fmt.Sprintf("/repos/%s/commits/%s/pulls", repo, url.PathEscape(sha)))
	if err != nil {
		return nil, err
	}
	numbers := make([]int, 0, len(pulls))
	for _, p := range pulls {
		numbers = append(numbers, p.Number)
	}
	cache[sha] = numbers
	return numbers, nil
}
