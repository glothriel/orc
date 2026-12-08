package github

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	"orc/internal/core"
)

// conflictChanged returns the pull requests of open (see openPRs) whose mergeable_state is dirty, unknown or empty. A push to
// the base branch does not update the pull request, so the search for
// updated pull requests misses the conflict it causes; each open pull
// request costs one GET /pulls/{n}. Dirty ones are returned on every pass
// (the differ emits github.pr_conflicted once per head commit), unknown ones until
// GitHub has computed the state; clean ones cause no snapshot read.
func (s *Source) conflictChanged(ctx context.Context, open map[string]map[int]bool) ([]core.EntityRef, error) {
	repos := make([]string, 0, len(open))
	for repo := range open {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	var refs []core.EntityRef
	for _, repo := range repos {
		numbers := make([]int, 0, len(open[repo]))
		for n := range open[repo] {
			numbers = append(numbers, n)
		}
		sort.Ints(numbers)
		for _, n := range numbers {
			pr, err := s.getPull(ctx, repo, n)
			if err != nil {
				return nil, err
			}
			if pr.MergeableState == nil {
				refs = append(refs, prRef(repo, n))
				continue
			}
			switch *pr.MergeableState {
			case "dirty", "unknown", "":
				refs = append(refs, prRef(repo, n))
			}
		}
	}
	return refs, nil
}

// getPull reads one pull request.
func (s *Source) getPull(ctx context.Context, repo string, n int) (pull, error) {
	var pr pull
	if err := s.c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), nil, &pr); err != nil {
		return pull{}, err
	}
	return pr, nil
}
