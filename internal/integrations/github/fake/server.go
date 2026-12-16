package fake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (g *GitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /search/issues", g.search)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", g.listPulls)
	mux.HandleFunc("POST /repos/{owner}/{repo}/pulls", g.createPull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}", g.getPull)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/pulls/{n}", g.updatePull)
	mux.HandleFunc("PUT /repos/{owner}/{repo}/pulls/{n}/merge", g.mergePull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}/reviews", g.listReviews)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}/comments", g.listReviewComments)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{n}", g.getIssue)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/issues/{n}", g.patchIssue)
	mux.HandleFunc("POST /repos/{owner}/{repo}/pulls/{n}/comments/{id}/replies", g.replyReviewComment)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{n}/comments", g.listComments)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{n}/comments", g.createComment)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/issues/comments/{id}", g.updateComment)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{n}/labels", g.addLabels)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{n}/labels", g.listLabels)
	mux.HandleFunc("DELETE /repos/{owner}/{repo}/issues/{n}/labels/{name}", g.deleteLabel)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{n}/events", g.listIssueEvents)
	mux.HandleFunc("POST /repos/{owner}/{repo}/labels", g.createLabel)
	mux.HandleFunc("GET /orgs/{org}/repos", g.listOrgRepos)
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", g.listRuns)
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}", g.getRun)
	mux.HandleFunc("POST /repos/{owner}/{repo}/actions/workflows/{workflow}/dispatches", g.dispatch)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", g.commitPulls)
	mux.HandleFunc("GET /repos/{owner}/{repo}/collaborators/{login}/permission", g.getPermission)
	mux.HandleFunc("DELETE /repos/{owner}/{repo}/git/refs/{ref...}", g.deleteRef)
	mux.HandleFunc("GET /repos/{owner}/{repo}", g.getRepo)
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", g.getContent)
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", g.getInstallation)
	mux.HandleFunc("GET /orgs/{org}/installation", g.getInstallation)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", g.createAccessToken)
	mux.HandleFunc("GET /app", g.getApp)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.requests = append(g.requests, r.Method+" "+r.URL.Path)
		if appEndpoint(r) {
			if err := g.checkJWTLocked(r.Header.Get("Authorization")); err != nil {
				writeErr(w, http.StatusUnauthorized, err.Error())
				return
			}
		} else if g.token != "" && r.Header.Get("Authorization") != "Bearer "+g.token {
			writeErr(w, http.StatusUnauthorized, "Bad credentials")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"message": msg})
}

func repoOf(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }

func (g *GitHub) prOf(w http.ResponseWriter, r *http.Request) *PR {
	n, _ := strconv.Atoi(r.PathValue("n"))
	p, err := g.pr(repoOf(r), n)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Not Found")
		return nil
	}
	return p
}

// page applies per_page and page to a list.
func page[T any](r *http.Request, items []T) []T {
	per, err := strconv.Atoi(r.URL.Query().Get("per_page"))
	if err != nil || per <= 0 {
		per = 30
	}
	pg, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || pg <= 0 {
		pg = 1
	}
	from := (pg - 1) * per
	if from >= len(items) {
		return []T{}
	}
	return items[from:min(from+per, len(items))]
}

func userJSON(u User) map[string]any {
	t := "User"
	if u.Bot {
		t = "Bot"
	}
	return map[string]any{"login": u.Login, "type": t}
}

func pullJSON(p *PR) map[string]any {
	labels := []any{}
	for _, l := range p.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	out := map[string]any{"number": p.Number, "html_url": htmlURL(p.Repo, p.Number), "state": p.State, "merged": p.Merged, "locked": p.Locked,
		"title": p.Title, "body": p.Body, "labels": labels, "head": map[string]any{"ref": p.Head, "sha": p.HeadSHA}, "base": map[string]any{"ref": p.Base},
		"user": userJSON(User{Login: "author"}), "merged_by": nil, "updated_at": p.Updated.UTC().Format(time.RFC3339)}
	switch p.Mergeable {
	case "":
		out["mergeable_state"], out["mergeable"] = nil, nil
	case "unknown":
		out["mergeable_state"], out["mergeable"] = "unknown", nil
	default:
		out["mergeable_state"], out["mergeable"] = p.Mergeable, p.Mergeable != "dirty"
	}
	if p.Merged {
		out["merged_by"] = userJSON(p.MergedBy)
	}
	return out
}

var (
	repoQ    = regexp.MustCompile(`(?:repo|org):(\S+)`)
	updatedQ = regexp.MustCompile(`updated:>=(\S+)`)
)

func (g *GitHub) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	var since time.Time
	if m := updatedQ.FindStringSubmatch(q); m != nil {
		t, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "bad updated")
			return
		}
		since = t
	}
	items := []any{}
	issues, prs := !strings.Contains(q, "is:pr"), !strings.Contains(q, "is:issue")
	open := strings.Contains(q, "is:open")
	seen := map[string]bool{} // scopes are ORed: an item matching several is listed once
	for _, m := range repoQ.FindAllStringSubmatch(q, -1) {
		scope := m[1]
		if strings.HasPrefix(m[0], "org:") {
			scope += "/*"
		}
		for _, p := range g.prsOf(scope) {
			if prs && !p.Updated.Before(since) && (!open || p.State == "open") && !seen[key(p.Repo, p.Number)] {
				seen[key(p.Repo, p.Number)] = true
				items = append(items, map[string]any{"number": p.Number, "pull_request": map[string]any{},
					"repository_url": "https://api.github.test/repos/" + p.Repo})
			}
		}
		for _, is := range g.issuesOf(scope) {
			if issues && !is.Updated.Before(since) && (!open || is.State == "open") && !seen[key(is.Repo, is.Number)] {
				seen[key(is.Repo, is.Number)] = true
				items = append(items, map[string]any{"number": is.Number, "repository_url": "https://api.github.test/repos/" + is.Repo})
			}
		}
	}
	items = page(r, items)
	writeJSON(w, http.StatusOK, map[string]any{"total_count": len(items), "items": items})
}

func (g *GitHub) listPulls(w http.ResponseWriter, r *http.Request) {
	head := r.URL.Query().Get("head")
	state := r.URL.Query().Get("state")
	out := []any{}
	for _, p := range g.prsOf(repoOf(r)) {
		_, branch, _ := strings.Cut(head, ":")
		if (head == "" || p.Head == branch) && (state == "" || state == "all" || p.State == state) {
			out = append(out, pullJSON(p))
		}
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

type pullBody struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

func (g *GitHub) createPull(w http.ResponseWriter, r *http.Request) {
	var b pullBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Head == "" || b.Base == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	for _, p := range g.prsOf(repoOf(r)) {
		if p.Head == b.Head && p.State == "open" {
			writeErr(w, http.StatusUnprocessableEntity, "A pull request already exists")
			return
		}
	}
	n := g.addPRLocked(repoOf(r), b.Head, b.Base, b.Title, b.Body)
	writeJSON(w, http.StatusCreated, pullJSON(g.prs[key(repoOf(r), n)]))
}

func (g *GitHub) getPull(w http.ResponseWriter, r *http.Request) {
	if p := g.prOf(w, r); p != nil {
		writeJSON(w, http.StatusOK, pullJSON(p))
	}
}

func (g *GitHub) updatePull(w http.ResponseWriter, r *http.Request) {
	p := g.prOf(w, r)
	if p == nil {
		return
	}
	var b pullBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	p.Title, p.Body = b.Title, b.Body
	if b.Base != "" {
		p.Base = b.Base
	}
	g.touch(p)
	writeJSON(w, http.StatusOK, pullJSON(p))
}

func (g *GitHub) mergePull(w http.ResponseWriter, r *http.Request) {
	p := g.prOf(w, r)
	if p == nil {
		return
	}
	var b struct {
		Method string `json:"merge_method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if p.Merged || p.State != "open" {
		writeErr(w, http.StatusMethodNotAllowed, "Pull Request is not mergeable")
		return
	}
	if b.Method == "" {
		b.Method = "merge"
	}
	if err := g.mergeLocked(p, g.bot, b.Method); err != nil {
		writeErr(w, http.StatusMethodNotAllowed, "Pull Request is not mergeable: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merged": true})
}

func (g *GitHub) listReviews(w http.ResponseWriter, r *http.Request) {
	p := g.prOf(w, r)
	if p == nil {
		return
	}
	out := []any{}
	for _, rv := range p.reviews {
		out = append(out, map[string]any{"id": rv.id, "state": rv.state, "body": rv.body, "user": userJSON(rv.user)})
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

func (g *GitHub) listReviewComments(w http.ResponseWriter, r *http.Request) {
	p := g.prOf(w, r)
	if p == nil {
		return
	}
	out := []any{}
	for _, rv := range p.reviews {
		for _, c := range rv.comments {
			out = append(out, map[string]any{"id": c.ID, "in_reply_to_id": c.InReplyTo, "pull_request_review_id": rv.id, "path": c.Path, "line": c.Line, "body": c.Body,
				"html_url": fmt.Sprintf("https://github.test/%s/pull/%d#discussion_r%d", repoOf(r), p.Number, c.ID)})
		}
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

// replyReviewComment posts a one-comment COMMENTED review by the bot
// user, a reply in the thread of the comment {id}.
func (g *GitHub) replyReviewComment(w http.ResponseWriter, r *http.Request) {
	p := g.prOf(w, r)
	if p == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var target *ReviewComment
	for _, rv := range p.reviews {
		for i := range rv.comments {
			if rv.comments[i].ID == id {
				target = &rv.comments[i]
			}
		}
	}
	var b struct {
		Body string `json:"body"`
	}
	if target == nil {
		writeErr(w, http.StatusNotFound, "Not Found")
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Body == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	rc := ReviewComment{ID: g.id(), InReplyTo: id, Path: target.Path, Line: target.Line, Body: b.Body}
	p.reviews = append(p.reviews, review{id: g.id(), user: g.bot, state: "COMMENTED", comments: []ReviewComment{rc}})
	g.touch(p)
	writeJSON(w, http.StatusCreated, map[string]any{"id": rc.ID, "in_reply_to_id": id, "body": rc.Body, "path": rc.Path,
		"html_url": fmt.Sprintf("https://github.test/%s/pull/%d#discussion_r%d", repoOf(r), p.Number, rc.ID), "user": userJSON(g.bot)})
}

func commentJSON(repo string, n int, c comment) map[string]any {
	return map[string]any{"id": c.id, "body": c.body, "user": userJSON(c.user), "html_url": commentURL(repo, n, c.id)}
}

// threadOf resolves the issue or pull request {n} of the path (404 when
// there is none).
func (g *GitHub) threadOf(w http.ResponseWriter, r *http.Request) (thread, int, bool) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	th, err := g.threadLocked(repoOf(r), n)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Not Found")
		return thread{}, 0, false
	}
	return th, n, true
}

func (g *GitHub) getIssue(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	if is, ok := g.issues[key(repoOf(r), n)]; ok {
		labels := []any{}
		for _, l := range is.Labels {
			labels = append(labels, map[string]any{"name": l})
		}
		out := map[string]any{"number": is.Number, "title": is.Title, "body": is.Body, "state": is.State,
			"labels": labels, "html_url": fmt.Sprintf("https://github.test/%s/issues/%d", is.Repo, is.Number), "user": userJSON(User{Login: "author"}),
			"updated_at": is.Updated.UTC().Format(time.RFC3339)}
		if is.State == "closed" && is.ClosedBy.Login != "" {
			out["closed_by"] = userJSON(is.ClosedBy)
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if p, err := g.pr(repoOf(r), n); err == nil {
		out := pullJSON(p)
		out["pull_request"] = map[string]any{}
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeErr(w, http.StatusNotFound, "Not Found")
}

// patchIssue changes the state of an issue or a pull request.
func (g *GitHub) patchIssue(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	var b struct {
		State       string `json:"state"`
		StateReason string `json:"state_reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || (b.State != "open" && b.State != "closed") {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	if p, err := g.pr(repoOf(r), n); err == nil {
		if b.State == "closed" && p.State == "open" {
			p.State = "closed"
		} else if b.State == "open" && !p.Merged {
			p.State = "open"
		}
		g.touch(p)
		out := pullJSON(p)
		out["pull_request"] = map[string]any{}
		writeJSON(w, http.StatusOK, out)
		return
	}
	is, ok := g.issues[key(repoOf(r), n)]
	if !ok {
		writeErr(w, http.StatusNotFound, "Not Found")
		return
	}
	is.State, is.StateReason, is.ClosedBy = b.State, b.StateReason, User{}
	if b.State == "closed" {
		is.ClosedBy = g.bot
	}
	g.touchIssue(is)
	writeJSON(w, http.StatusOK, map[string]any{"number": is.Number, "state": is.State, "state_reason": is.StateReason})
}

// deleteRef deletes a branch ref; a missing one is GitHub's 422.
func (g *GitHub) deleteRef(w http.ResponseWriter, r *http.Request) {
	branch, ok := strings.CutPrefix(r.PathValue("ref"), "heads/")
	repo := repoOf(r)
	if !ok || !g.branches[repo][branch] {
		writeErr(w, http.StatusUnprocessableEntity, "Reference does not exist")
		return
	}
	delete(g.branches[repo], branch)
	w.WriteHeader(http.StatusNoContent)
}

func (g *GitHub) listComments(w http.ResponseWriter, r *http.Request) {
	th, n, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	out := []any{}
	for _, c := range *th.comments {
		out = append(out, commentJSON(repoOf(r), n, c))
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

func (g *GitHub) createComment(w http.ResponseWriter, r *http.Request) {
	th, n, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	var b struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	c := comment{id: g.id(), user: g.bot, body: b.Body}
	*th.comments = append(*th.comments, c)
	th.touch()
	writeJSON(w, http.StatusCreated, commentJSON(repoOf(r), n, c))
}

func (g *GitHub) updateComment(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var b struct {
		Body string `json:"body"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	numbers := []int{}
	for _, p := range g.prsOf(repoOf(r)) {
		numbers = append(numbers, p.Number)
	}
	for _, is := range g.issuesOf(repoOf(r)) {
		numbers = append(numbers, is.Number)
	}
	for _, n := range numbers {
		th, _ := g.threadLocked(repoOf(r), n)
		cs := *th.comments
		for i, c := range cs {
			if c.id == id {
				cs[i].body = b.Body
				writeJSON(w, http.StatusOK, commentJSON(repoOf(r), n, cs[i]))
				return
			}
		}
	}
	writeErr(w, http.StatusNotFound, "Not Found")
}

func (g *GitHub) addLabels(w http.ResponseWriter, r *http.Request) {
	th, _, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	var b struct {
		Labels []string `json:"labels"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	g.addLabelsLocked(th, g.bot, b.Labels...)
	writeJSON(w, http.StatusOK, []any{})
}

func (g *GitHub) listLabels(w http.ResponseWriter, r *http.Request) {
	th, _, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	out := []any{}
	for _, l := range *th.labels {
		out = append(out, map[string]any{"name": l})
	}
	writeJSON(w, http.StatusOK, out)
}

// deleteLabel answers 404 for a label the thread does not carry, as
// GitHub does.
func (g *GitHub) deleteLabel(w http.ResponseWriter, r *http.Request) {
	th, _, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	if !g.removeLabelLocked(th, g.bot, r.PathValue("name")) {
		writeErr(w, http.StatusNotFound, "Label does not exist")
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

// listIssueEvents serves the labeled and unlabeled events of an issue or a
// pull request, oldest first (the only event types the fake records).
func (g *GitHub) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	th, _, ok := g.threadOf(w, r)
	if !ok {
		return
	}
	out := []any{}
	for _, e := range *th.labelEvents {
		if g.clock.Now().Sub(e.at) < g.labelEventLag {
			continue
		}
		out = append(out, map[string]any{"id": e.id, "event": e.kind, "actor": userJSON(e.user),
			"label": map[string]any{"name": e.label}, "created_at": e.at.UTC().Format(time.RFC3339)})
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

func (g *GitHub) getRepo(w http.ResponseWriter, r *http.Request) {
	repo := g.repoLocked(repoOf(r))
	var desc any // null when empty, as on GitHub
	if repo.Description != "" {
		desc = repo.Description
	}
	writeJSON(w, http.StatusOK, map[string]any{"full_name": repoOf(r), "default_branch": repo.DefaultBranch, "description": desc})
}

func (g *GitHub) getContent(w http.ResponseWriter, r *http.Request) {
	path, _ := url.PathUnescape(r.PathValue("path"))
	c, ok := g.files[repoOf(r)+":"+path]
	if !ok {
		writeErr(w, http.StatusNotFound, "Not Found")
		return
	}
	if !strings.Contains(r.Header.Get("Accept"), "raw") {
		writeErr(w, http.StatusNotAcceptable, fmt.Sprintf("only raw content is served for %s", path))
		return
	}
	_, _ = w.Write([]byte(c))
}

func (g *GitHub) createLabel(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Name == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	repo := repoOf(r)
	if g.labelDenied[repo] {
		writeErr(w, http.StatusForbidden, "Resource not accessible")
		return
	}
	if _, ok := g.labels[repo][b.Name]; ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed",
			"errors": []any{map[string]any{"resource": "Label", "code": "already_exists", "field": "name"}}})
		return
	}
	if g.labels[repo] == nil {
		g.labels[repo] = map[string]string{}
	}
	g.labels[repo][b.Name] = b.Color
	writeJSON(w, http.StatusCreated, map[string]any{"name": b.Name, "color": b.Color})
}

// listOrgRepos lists the repositories of an organization the fake knows
// of (configured, with pull requests, issues or labels).
func (g *GitHub) listOrgRepos(w http.ResponseWriter, r *http.Request) {
	prefix := r.PathValue("org") + "/"
	set := map[string]bool{}
	for repo := range g.repos {
		set[repo] = true
	}
	for _, p := range g.prs {
		set[p.Repo] = true
	}
	for _, is := range g.issues {
		set[is.Repo] = true
	}
	for repo := range g.labels {
		set[repo] = true
	}
	names := []string{}
	for repo := range set {
		if strings.HasPrefix(repo, prefix) {
			names = append(names, repo)
		}
	}
	sort.Strings(names)
	out := []any{}
	for _, n := range names {
		out = append(out, map[string]any{"full_name": n})
	}
	writeJSON(w, http.StatusOK, page(r, out))
}

// getPermission answers as GitHub does: permission is only one of
// admin, write, read or none; role_name is the exact role.
func (g *GitHub) getPermission(w http.ResponseWriter, r *http.Request) {
	role := g.roles[roleKey(repoOf(r), r.PathValue("login"))]
	if role == "" {
		role = "none"
	}
	perm := role
	switch role {
	case "maintain":
		perm = "write"
	case "triage":
		perm = "read"
	}
	writeJSON(w, http.StatusOK, map[string]any{"permission": perm, "role_name": role, "user": map[string]any{"login": r.PathValue("login")}})
}
