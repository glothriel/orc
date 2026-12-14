package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"orc/internal/core"
)

// DispatchIDInput is the input that carries the dispatch ID where the API
// returns no run.
const DispatchIDInput = "orc_dispatch_id"

// Defaults of the search of a dispatched run in the fallback.
const (
	findTimeout  = 2 * time.Minute
	findInterval = 2 * time.Second
)

// WorkflowRuns starts and reads GitHub workflow runs.
type WorkflowRuns struct {
	c      *Client
	repos  []string
	apiURL string

	// FindTimeout and FindInterval bound the search of a dispatched run
	// in the fallback.
	FindTimeout, FindInterval time.Duration
}

// NewWorkflowRuns returns the GitHub workflow run boundary; repos are the
// patterns of plugins.github.repos and apiURL plugins.github.api_url: with
// it set the dispatched run is found by an input, not by GitHub's answer.
func NewWorkflowRuns(c *Client, repos []string, apiURL string) *WorkflowRuns {
	return &WorkflowRuns{c: c, repos: repos, apiURL: apiURL, FindTimeout: findTimeout, FindInterval: findInterval}
}

func (w *WorkflowRuns) check(repo string) error {
	if !core.MatchAnyRepo(w.repos, repo) {
		return fmt.Errorf("%w: repository %s is not among plugins.github.repos", core.ErrInvalidInput, repo)
	}
	return nil
}

func toRun(repo string, r workflowRun) core.GitHubWorkflowRun {
	return core.GitHubWorkflowRun{Repo: repo, ID: r.ID, URL: r.HTMLURL, Status: r.Status, Conclusion: r.Conclusion, Attempt: r.RunAttempt}
}

// Dispatch starts the GitHub workflow. Against github.com it asks for run
// details; with api_url set it passes dispatchID as the input
// orc_dispatch_id and finds the run by its display title, looking first for
// a run that an earlier attempt started.
func (w *WorkflowRuns) Dispatch(ctx context.Context, repo, workflow, ref string, inputs map[string]string, dispatchID string) (core.GitHubWorkflowRun, error) {
	if err := w.check(repo); err != nil {
		return core.GitHubWorkflowRun{}, err
	}
	fallback := w.apiURL != ""
	if fallback {
		if r, ok, err := w.find(ctx, repo, dispatchID); err != nil || ok {
			return r, err
		}
	}
	if ref == "" {
		var rp repository
		if err := w.c.do(ctx, http.MethodGet, "/repos/"+repo, nil, &rp); err != nil {
			return core.GitHubWorkflowRun{}, err
		}
		ref = rp.DefaultBranch
	}
	in := map[string]string{}
	for k, v := range inputs {
		in[k] = v
	}
	body := map[string]any{"ref": ref}
	if fallback {
		in[DispatchIDInput] = dispatchID
	} else {
		body["return_run_details"] = true
	}
	if len(in) > 0 {
		body["inputs"] = in
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/%s/dispatches", repo, url.PathEscape(workflow))
	raw, err := w.c.raw(ctx, http.MethodPost, path, body, "application/vnd.github+json")
	if err != nil {
		var se *StatusError
		if fallback && errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity && strings.Contains(se.Message, DispatchIDInput) {
			return core.GitHubWorkflowRun{}, fmt.Errorf("workflow %s of %s does not declare the input %s (needed with plugins.github.api_url set, and used in its run-name): %w", workflow, repo, DispatchIDInput, err)
		}
		return core.GitHubWorkflowRun{}, err
	}
	if !fallback {
		return w.details(repo, workflow, raw)
	}
	return w.await(ctx, repo, dispatchID)
}

// details reads the run of GitHub's answer to a dispatch.
func (w *WorkflowRuns) details(repo, workflow string, raw []byte) (core.GitHubWorkflowRun, error) {
	var d struct {
		ID      int64  `json:"workflow_run_id"`
		HTMLURL string `json:"html_url"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return core.GitHubWorkflowRun{}, fmt.Errorf("github dispatch %s: decode: %w", workflow, err)
		}
	}
	if d.ID == 0 {
		return core.GitHubWorkflowRun{}, fmt.Errorf("github dispatched %s of %s but returned no run details: the GitHub workflow run cannot be tied to this node", workflow, repo)
	}
	return core.GitHubWorkflowRun{Repo: repo, ID: d.ID, URL: d.HTMLURL, Status: "queued"}, nil
}

// find looks for the run whose display title contains the dispatch ID.
func (w *WorkflowRuns) find(ctx context.Context, repo, dispatchID string) (core.GitHubWorkflowRun, bool, error) {
	var resp struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/repos/%s/actions/runs?event=workflow_dispatch&per_page=100", repo)
	if err := w.c.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return core.GitHubWorkflowRun{}, false, err
	}
	for _, r := range resp.Runs {
		if strings.Contains(r.DisplayTitle, dispatchID) || strings.Contains(r.Name, dispatchID) {
			return toRun(repo, r), true, nil
		}
	}
	return core.GitHubWorkflowRun{}, false, nil
}

// await polls find until the run appears or FindTimeout passes.
func (w *WorkflowRuns) await(ctx context.Context, repo, dispatchID string) (core.GitHubWorkflowRun, error) {
	deadline := time.Now().Add(w.FindTimeout)
	for {
		r, ok, err := w.find(ctx, repo, dispatchID)
		if err != nil || ok {
			return r, err
		}
		if !time.Now().Before(deadline) {
			return core.GitHubWorkflowRun{}, fmt.Errorf("no GitHub workflow run of %s with %s %s appeared within %s: does the workflow use the input in its run-name?", repo, DispatchIDInput, dispatchID, w.FindTimeout)
		}
		select {
		case <-ctx.Done():
			return core.GitHubWorkflowRun{}, fmt.Errorf("waiting for the GitHub workflow run: %w", ctx.Err())
		case <-time.After(w.FindInterval):
		}
	}
}
