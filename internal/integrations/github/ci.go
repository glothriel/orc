package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
)

// CI states of a pull request's head commit (ci.State).
const (
	ciNone    = "none"
	ciPending = "pending"
	ciFailure = "failure"
	ciSuccess = "success"
)

// ci is the GitHub workflow run result of a pull request's head commit: SHA is
// the commit, State one of none, pending, failure and success, Failed the
// failed workflows (empty unless State is failure).
type ci struct {
	SHA    string  `json:"sha"`
	State  string  `json:"state"`
	Failed []ciRun `json:"failed"`
}

// ciRun is a failed workflow run.
type ciRun struct {
	Workflow   string `json:"workflow"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url"`
}

// failedConclusion reports whether the conclusion of a completed run fails
// the commit; every other conclusion (success, skipped, neutral,
// cancelled, action_required, ...) does not.
func failedConclusion(c string) bool {
	switch c {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

// fetchCI lists the workflow runs of sha in repo and aggregates them.
func (s *Source) fetchCI(ctx context.Context, repo, sha string) (ci, error) {
	if sha == "" {
		return aggregateCI(sha, nil), nil
	}
	runs, err := listRuns(ctx, s.c, fmt.Sprintf("/repos/%s/actions/runs?head_sha=%s", repo, url.QueryEscape(sha)))
	if err != nil {
		return ci{}, err
	}
	return aggregateCI(sha, runs), nil
}

// listRuns fetches every page (100 per page) of a workflow run list,
// whose answer is an object holding the runs rather than an array.
func listRuns(ctx context.Context, c *Client, path string) ([]workflowRun, error) {
	var all []workflowRun
	for page := 1; ; page++ {
		var res struct {
			WorkflowRuns []workflowRun `json:"workflow_runs"`
		}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s&per_page=100&page=%d", path, page), nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.WorkflowRuns...)
		if len(res.WorkflowRuns) < 100 {
			return all, nil
		}
	}
}

// aggregateCI keeps the latest run of every workflow (greatest created_at,
// then greatest ID) and derives the state of sha: none without runs,
// pending while a kept run is not completed, failure when a kept run
// failed, success otherwise.
func aggregateCI(sha string, runs []workflowRun) ci {
	latest := map[int64]workflowRun{}
	for _, r := range runs {
		k, ok := latest[r.WorkflowID]
		if !ok || r.CreatedAt.After(k.CreatedAt) || (r.CreatedAt.Equal(k.CreatedAt) && r.ID > k.ID) {
			latest[r.WorkflowID] = r
		}
	}
	out := ci{SHA: sha, State: ciNone, Failed: []ciRun{}}
	if len(latest) == 0 {
		return out
	}
	out.State = ciSuccess
	for _, r := range latest {
		if r.Status != "completed" {
			out.State = ciPending
			out.Failed = []ciRun{}
			return out
		}
		if failedConclusion(r.Conclusion) {
			out.State = ciFailure
			out.Failed = append(out.Failed, ciRun{Workflow: r.Name, Conclusion: r.Conclusion, URL: r.HTMLURL})
		}
	}
	sort.Slice(out.Failed, func(i, j int) bool {
		if out.Failed[i].Workflow != out.Failed[j].Workflow {
			return out.Failed[i].Workflow < out.Failed[j].Workflow
		}
		return out.Failed[i].URL < out.Failed[j].URL
	})
	return out
}
