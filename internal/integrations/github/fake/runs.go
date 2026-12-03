package fake

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Run is a GitHub Actions workflow run of a commit: Status is queued,
// in_progress or completed, Conclusion (of a completed run) success,
// failure, cancelled, ... A run lists the open pull requests of its
// repository whose head is its commit, unless NoPullRequests (as GitHub
// does for a pull request from a fork).
type Run struct {
	HeadSHA        string
	WorkflowID     int64
	Name           string
	Status         string
	Conclusion     string
	NoPullRequests bool
}

type run struct {
	Run
	id               int64
	created, updated time.Time
}

// AddRun starts a workflow run in a repository, delivers a workflow_run
// webhook (SetWebhook) and returns its ID. Like on GitHub, runs do not
// update the pull request of their commit.
func (g *GitHub) AddRun(repo string, r Run) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock.Now()
	rn := &run{Run: r, id: g.id(), created: now, updated: now}
	g.runs[repo] = append(g.runs[repo], rn)
	g.notifyRunLocked(repo, rn, "requested")
	return rn.id
}

// UpdateRun changes the status and conclusion of a workflow run and
// delivers a workflow_run webhook.
func (g *GitHub) UpdateRun(repo string, id int64, status, conclusion string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, rn := range g.runs[repo] {
		if rn.id == id {
			rn.Status, rn.Conclusion, rn.updated = status, conclusion, g.clock.Now()
			action := "in_progress"
			if status == "completed" {
				action = "completed"
			}
			g.notifyRunLocked(repo, rn, action)
			return
		}
	}
	panic(fmt.Sprintf("workflow run %s/%d not found", repo, id))
}

// listRuns serves the workflow runs of a repository, newest first,
// filtered by head_sha and created (only the form >=<RFC 3339 time>).
func (g *GitHub) listRuns(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	sha := r.URL.Query().Get("head_sha")
	var since time.Time
	if c := r.URL.Query().Get("created"); c != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimPrefix(c, ">="))
		if err != nil || !strings.HasPrefix(c, ">=") {
			writeErr(w, http.StatusUnprocessableEntity, "unsupported created filter "+c)
			return
		}
		since = t
	}
	runs := []*run{}
	for _, rn := range g.runs[repo] {
		if (sha == "" || rn.HeadSHA == sha) && !rn.created.Before(since) {
			runs = append(runs, rn)
		}
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].id > runs[j].id })
	out := []any{}
	for _, rn := range runs {
		var conclusion any // null until completed, as on GitHub
		if rn.Conclusion != "" {
			conclusion = rn.Conclusion
		}
		out = append(out, map[string]any{"id": rn.id, "workflow_id": rn.WorkflowID, "name": rn.Name, "run_attempt": 1,
			"head_sha": rn.HeadSHA, "status": rn.Status, "conclusion": conclusion, "pull_requests": g.runPullsLocked(repo, rn),
			"html_url":   fmt.Sprintf("https://github.test/%s/actions/runs/%d", repo, rn.id),
			"created_at": rn.created.UTC().Format(time.RFC3339), "updated_at": rn.updated.UTC().Format(time.RFC3339)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"total_count": len(out), "workflow_runs": page(r, out)})
}

// runPullsLocked is the pull_requests list of a run: the open pull
// requests of its repository whose head is its commit.
func (g *GitHub) runPullsLocked(repo string, rn *run) []any {
	out := []any{}
	if rn.NoPullRequests {
		return out
	}
	for _, p := range g.prsOf(repo) {
		if p.State == "open" && p.HeadSHA == rn.HeadSHA {
			out = append(out, map[string]any{"number": p.Number})
		}
	}
	return out
}

// commitPulls serves the pull requests of a repository, in any state,
// whose head is the commit {sha}.
func (g *GitHub) commitPulls(w http.ResponseWriter, r *http.Request) {
	out := []any{}
	for _, p := range g.prsOf(repoOf(r)) {
		if p.HeadSHA == r.PathValue("sha") {
			out = append(out, pullJSON(p))
		}
	}
	writeJSON(w, http.StatusOK, page(r, out))
}
