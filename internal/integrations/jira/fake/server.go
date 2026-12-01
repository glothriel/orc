package fake

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (j *Jira) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rest/api/3/search/jql", j.search)
	mux.HandleFunc("GET /rest/api/3/issue/{key}", j.getIssue)
	mux.HandleFunc("GET /rest/api/3/issue/{key}/comment", j.listComments)
	mux.HandleFunc("POST /rest/api/3/issue/{key}/comment", j.createComment)
	mux.HandleFunc("PUT /rest/api/3/issue/{key}/comment/{id}", j.updateComment)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if j.email != "" || j.token != "" {
			u, p, ok := r.BasicAuth()
			if !ok || u != j.email || p != j.token {
				writeErr(w, http.StatusUnauthorized, "Client must be authenticated")
				return
			}
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"errorMessages": []string{msg}})
}

func (j *Jira) issueOf(w http.ResponseWriter, r *http.Request) *Issue {
	is, ok := j.issues[r.PathValue("key")]
	if !ok {
		writeErr(w, http.StatusNotFound, "Issue does not exist or you do not have permission to see it.")
		return nil
	}
	return is
}

var relative = regexp.MustCompile(`updated >= -(\d+)m`)

// search supports "<anything> AND updated >= -Nm" (the JQL the source
// sends) and pages of maxResults with nextPageToken = offset.
func (j *Jira) search(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JQL           string `json:"jql"`
		MaxResults    int    `json:"maxResults"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	var since time.Time
	if m := relative.FindStringSubmatch(req.JQL); m != nil {
		n, _ := strconv.Atoi(m[1])
		since = j.clock.Now().Add(-time.Duration(n) * time.Minute)
	}
	keys := make([]string, 0, len(j.issues))
	for k, is := range j.issues {
		if !is.Updated.Before(since) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	from, _ := strconv.Atoi(req.NextPageToken)
	per := req.MaxResults
	if per <= 0 {
		per = 50
	}
	issues := []any{}
	for _, k := range keys[min(from, len(keys)):min(from+per, len(keys))] {
		issues = append(issues, map[string]any{"key": k})
	}
	res := map[string]any{"issues": issues}
	if from+per < len(keys) {
		res["nextPageToken"] = strconv.Itoa(from + per)
	}
	writeJSON(w, http.StatusOK, res)
}

func doc(text string) map[string]any {
	var paras []any
	for _, p := range strings.Split(text, "\n\n") {
		paras = append(paras, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": p}}})
	}
	return map[string]any{"type": "doc", "version": 1, "content": paras}
}

func textOf(n any) string {
	switch v := n.(type) {
	case []any:
		var parts []string
		for _, c := range v {
			parts = append(parts, textOf(c))
		}
		sep := ""
		if len(v) > 0 {
			if m, ok := v[0].(map[string]any); ok && m["type"] == "paragraph" {
				sep = "\n\n"
			}
		}
		return strings.Join(parts, sep)
	case map[string]any:
		switch v["type"] {
		case "text":
			s, _ := v["text"].(string)
			return s
		case "hardBreak":
			return "\n"
		}
		return textOf(v["content"])
	}
	return ""
}

func commentJSON(c Comment, props bool) map[string]any {
	out := map[string]any{"id": c.ID, "author": map[string]any{"accountId": c.AccountID, "displayName": c.AccountID}, "body": doc(c.Text)}
	if props {
		p := []any{}
		if c.Marker != "" {
			p = append(p, map[string]any{"key": "orc", "value": map[string]any{"marker": c.Marker}})
		}
		out["properties"] = p
	}
	return out
}

// commentPage returns comments[start:start+max] in the Jira page format;
// the issue field embeds at most 2 comments to exercise paging.
func commentPage(is *Issue, start, max int, props bool) map[string]any {
	list := []any{}
	for _, c := range is.Comments[min(start, len(is.Comments)):min(start+max, len(is.Comments))] {
		list = append(list, commentJSON(c, props))
	}
	return map[string]any{"startAt": start, "maxResults": max, "total": len(is.Comments), "comments": list}
}

func (j *Jira) getIssue(w http.ResponseWriter, r *http.Request) {
	is := j.issueOf(w, r)
	if is == nil {
		return
	}
	var description any // Jira sends null for an empty description
	if is.Description != "" {
		description = doc(is.Description)
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": is.Key, "fields": map[string]any{
		"summary": is.Summary, "description": description,
		"labels": is.Labels, "status": map[string]any{"name": is.Status}, "comment": commentPage(is, 0, 2, false)}})
}

func (j *Jira) listComments(w http.ResponseWriter, r *http.Request) {
	is := j.issueOf(w, r)
	if is == nil {
		return
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("startAt"))
	per, err := strconv.Atoi(r.URL.Query().Get("maxResults"))
	if err != nil || per <= 0 {
		per = 50
	}
	writeJSON(w, http.StatusOK, commentPage(is, start, per, strings.Contains(r.URL.Query().Get("expand"), "properties")))
}

type commentBody struct {
	Body       any `json:"body"`
	Properties []struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	} `json:"properties"`
}

func (j *Jira) createComment(w http.ResponseWriter, r *http.Request) {
	is := j.issueOf(w, r)
	if is == nil {
		return
	}
	var b commentBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	marker := ""
	for _, p := range b.Properties {
		if p.Key == "orc" {
			marker, _ = p.Value["marker"].(string)
		}
	}
	c := j.addCommentLocked(is, j.bot, textOf(b.Body), marker)
	writeJSON(w, http.StatusCreated, commentJSON(c, false))
}

func (j *Jira) updateComment(w http.ResponseWriter, r *http.Request) {
	is := j.issueOf(w, r)
	if is == nil {
		return
	}
	var b commentBody
	_ = json.NewDecoder(r.Body).Decode(&b)
	for i, c := range is.Comments {
		if c.ID == r.PathValue("id") {
			is.Comments[i].Text = textOf(b.Body)
			writeJSON(w, http.StatusOK, commentJSON(is.Comments[i], false))
			return
		}
	}
	writeErr(w, http.StatusNotFound, "comment not found")
}
