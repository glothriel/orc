package fake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Run is a GitHub workflow run of a commit: Status is queued,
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
	// Branch is the head branch; Attempt the run attempt (default 1).
	Branch  string
	Attempt int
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

// RerunRun starts the next attempt of a workflow run: it is in progress again.
func (g *GitHub) RerunRun(repo string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, rn := range g.runs[repo] {
		if rn.id == id {
			rn.Attempt = max(rn.Attempt, 1) + 1
			rn.Status, rn.Conclusion, rn.updated = "in_progress", "", g.clock.Now()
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
		out = append(out, map[string]any{"id": rn.id, "workflow_id": rn.WorkflowID, "name": rn.Name, "run_attempt": max(rn.Attempt, 1), "head_branch": rn.Branch, "display_title": rn.Name,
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

// DeclareWorkflowInputs declares the workflow_dispatch inputs of a GitHub
// workflow of a repository: a dispatch with another input gets 422. A
// workflow never declared accepts none. A dispatched run is named
// "run <inputs>" (its run-name) from the declared inputs, so one declaring
// orc_dispatch_id carries the ID in its name.
func (g *GitHub) DeclareWorkflowInputs(repo, workflow string, inputs ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowInputs[repo+"/"+workflow] = inputs
}

// NoRunDetails makes dispatches answer 204 without run details, as GitHub
// Enterprise Server does.
func (g *GitHub) NoRunDetails() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.noDetails = true
}

// UntitledRuns makes dispatched runs ignore the inputs in their name, as a
// workflow without run-name does.
func (g *GitHub) UntitledRuns() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.untitled = true
}

// Dispatched returns the number of workflow_dispatch requests served.
func (g *GitHub) Dispatched() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, r := range g.requests {
		if strings.HasPrefix(r, "POST ") && strings.HasSuffix(r, "/dispatches") {
			n++
		}
	}
	return n
}

func (g *GitHub) dispatch(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	var body struct {
		Ref              string            `json:"ref"`
		Inputs           map[string]string `json:"inputs"`
		ReturnRunDetails bool              `json:"return_run_details"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Ref == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Required parameter 'ref' missing")
		return
	}
	declared := g.workflowInputs[repo+"/"+r.PathValue("workflow")]
	names := make([]string, 0, len(body.Inputs))
	for k := range body.Inputs {
		names = append(names, k)
	}
	sort.Strings(names)
	var unexpected []string
	var title []string
	for _, k := range names {
		if !contains(declared, k) {
			unexpected = append(unexpected, fmt.Sprintf("%q", k))
			continue
		}
		title = append(title, body.Inputs[k])
	}
	if len(unexpected) > 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Unexpected inputs provided: ["+strings.Join(unexpected, ", ")+"]")
		return
	}
	if g.untitled {
		title = nil
	}
	now := g.clock.Now()
	rn := &run{Run: Run{Name: "run " + strings.Join(title, " "), Status: "queued"}, id: g.id(), created: now, updated: now}
	g.runs[repo] = append(g.runs[repo], rn)
	g.notifyRunLocked(repo, rn, "requested")
	if !body.ReturnRunDetails || g.noDetails {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	u := fmt.Sprintf("https://github.test/%s/actions/runs/%d", repo, rn.id)
	writeJSON(w, http.StatusOK, map[string]any{"workflow_run_id": rn.id, "run_url": u, "html_url": u})
}

func (g *GitHub) getRun(w http.ResponseWriter, r *http.Request) {
	repo := repoOf(r)
	for _, rn := range g.runs[repo] {
		if fmt.Sprint(rn.id) == r.PathValue("id") {
			var conclusion any
			if rn.Conclusion != "" {
				conclusion = rn.Conclusion
			}
			writeJSON(w, http.StatusOK, map[string]any{"id": rn.id, "workflow_id": rn.WorkflowID, "name": rn.Name, "display_title": rn.Name,
				"run_attempt": max(rn.Attempt, 1), "head_branch": rn.Branch, "head_sha": rn.HeadSHA, "status": rn.Status, "conclusion": conclusion,
				"html_url": fmt.Sprintf("https://github.test/%s/actions/runs/%d", repo, rn.id)})
			return
		}
	}
	writeErr(w, http.StatusNotFound, "Not Found")
}
