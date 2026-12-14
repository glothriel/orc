package fake

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	mux.HandleFunc("GET /rest/api/3/issue/{key}/editmeta", j.editMeta)
	mux.HandleFunc("PUT /rest/api/3/issue/{key}", j.updateIssue)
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
		JQL           string   `json:"jql"`
		MaxResults    int      `json:"maxResults"`
		NextPageToken string   `json:"nextPageToken"`
		Fields        []string `json:"fields"`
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
		if !is.Updated.Before(since) && matches(req.JQL, is) {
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
		issues = append(issues, map[string]any{"key": k, "fields": issueFields(j.issues[k], req.Fields)})
	}
	res := map[string]any{"issues": issues}
	if from+per < len(keys) {
		res["nextPageToken"] = strconv.Itoa(from + per)
	}
	writeJSON(w, http.StatusOK, res)
}

var (
	keyClause     = regexp.MustCompile(`\bkey = ([A-Za-z0-9_-]+)`)
	projectClause = regexp.MustCompile(`\bproject = ([A-Za-z0-9_]+)`)
	labelClause   = regexp.MustCompile(`\blabels = ([A-Za-z0-9_:.-]+)`)
	statusClause  = regexp.MustCompile(`\bstatus = "?([A-Za-z0-9 ]+?)"?(?: AND|\)|$)`)
)

// matches applies the clauses `key = K`, `project = P`, `labels = L` and
// `status = S` found anywhere in jql as AND conditions (parentheses and
// other clauses are ignored).
func matches(jql string, is *Issue) bool {
	if m := keyClause.FindStringSubmatch(jql); m != nil && m[1] != is.Key {
		return false
	}
	for _, m := range projectClause.FindAllStringSubmatch(jql, -1) {
		if !strings.HasPrefix(is.Key, m[1]+"-") {
			return false
		}
	}
	if m := labelClause.FindStringSubmatch(jql); m != nil && !slices.Contains(is.Labels, m[1]) {
		return false
	}
	if m := statusClause.FindStringSubmatch(jql); m != nil && is.Status != m[1] {
		return false
	}
	return true
}

const timeFormat = "2006-01-02T15:04:05.000-0700"

// issueFields returns the base fields of an issue and its extra fields;
// only is given (all when want is empty or has "*all").
func issueFields(is *Issue, want []string) map[string]any {
	all := len(want) == 0 || slices.Contains(want, "*all")
	out := map[string]any{}
	add := func(id string, v any) {
		if all || slices.Contains(want, id) {
			out[id] = v
		}
	}
	add("summary", is.Summary)
	add("labels", is.Labels)
	add("status", map[string]any{"name": is.Status})
	add("updated", is.Updated.Format(timeFormat))
	for id, v := range is.Fields {
		add(id, v)
	}
	return out
}

func fieldNames(is *Issue) map[string]string {
	names := map[string]string{"summary": "Summary", "description": "Description", "labels": "Labels",
		"status": "Status", "updated": "Updated", "comment": "Comment"}
	for id, n := range is.FieldNames {
		names[id] = n
	}
	return names
}

func doc(text string) map[string]any {
	var paras []any
	for _, p := range strings.Split(text, "\n\n") {
		paras = append(paras, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": p}}})
	}
	return map[string]any{"type": "doc", "version": 1, "content": paras}
}

// markerURL, withMarker and markerOf: orc's marker in a comment body, a
// last paragraph linking "orc" to markerURL + marker (same as the real
// client).
const markerURL = "https://orc.invalid/"

func withMarker(d map[string]any, marker string) map[string]any {
	link := map[string]any{"type": "link", "attrs": map[string]any{"href": markerURL + url.PathEscape(marker)}}
	text := map[string]any{"type": "text", "text": "orc", "marks": []any{link}}
	content, _ := d["content"].([]any)
	d["content"] = append(content, map[string]any{"type": "paragraph", "content": []any{text}})
	return d
}

func markerOf(n any) string {
	switch v := n.(type) {
	case []any:
		for _, c := range v {
			if m := markerOf(c); m != "" {
				return m
			}
		}
	case map[string]any:
		marks, _ := v["marks"].([]any)
		for _, mk := range marks {
			m, _ := mk.(map[string]any)
			attrs, _ := m["attrs"].(map[string]any)
			href, _ := attrs["href"].(string)
			if after, ok := strings.CutPrefix(href, markerURL); ok && m["type"] == "link" {
				if marker, err := url.PathUnescape(after); err == nil {
					return marker
				}
			}
		}
		return markerOf(v["content"])
	}
	return ""
}

// textOf is the plain text of an ADF value; nodes carrying orc's marker
// are left out.
func textOf(n any) string {
	switch v := n.(type) {
	case []any:
		var parts []string
		for _, c := range v {
			if markerOf(c) == "" {
				parts = append(parts, textOf(c))
			}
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

func commentJSON(c Comment) map[string]any {
	return map[string]any{"id": c.ID, "created": c.Created.Format(timeFormat), "author": map[string]any{"accountId": c.AccountID, "displayName": c.AccountID}, "body": c.Body}
}

// commentPage returns comments[start:start+max] in the Jira page format;
// the issue field embeds at most 2 comments to exercise paging.
func commentPage(is *Issue, start, max int) map[string]any {
	list := []any{}
	for _, c := range is.Comments[min(start, len(is.Comments)):min(start+max, len(is.Comments))] {
		list = append(list, commentJSON(c))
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
	fields := issueFields(is, nil)
	fields["description"] = description
	fields["comment"] = commentPage(is, 0, 2)
	res := map[string]any{"key": is.Key, "fields": fields}
	if r.URL.Query().Get("expand") == "names" {
		res["names"] = fieldNames(is)
	}
	writeJSON(w, http.StatusOK, res)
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
	writeJSON(w, http.StatusOK, commentPage(is, start, per))
}

type commentBody struct {
	Body any `json:"body"`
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
	c := j.addCommentLocked(is, j.bot, b.Body)
	writeJSON(w, http.StatusCreated, commentJSON(c))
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
			is.Comments[i].Body, is.Comments[i].Text = b.Body, textOf(b.Body)
			writeJSON(w, http.StatusOK, commentJSON(is.Comments[i]))
			return
		}
	}
	writeErr(w, http.StatusNotFound, "comment not found")
}

func (j *Jira) editMeta(w http.ResponseWriter, r *http.Request) {
	if j.issueOf(w, r) == nil {
		return
	}
	fields := map[string]any{}
	for _, f := range j.editable {
		m := map[string]any{"name": f.Name, "schema": map[string]any{"type": f.Type}}
		if len(f.Allowed) > 0 {
			var vals []any
			for _, a := range f.Allowed {
				vals = append(vals, map[string]any{"id": a, "value": a})
			}
			m["allowedValues"] = vals
		}
		fields[f.ID] = m
	}
	writeJSON(w, http.StatusOK, map[string]any{"fields": fields})
}

// updateIssue applies {"update":{"labels":[{"add"|"remove":l}]}} and
// {"fields":{id:value}}.
func (j *Jira) updateIssue(w http.ResponseWriter, r *http.Request) {
	is := j.issueOf(w, r)
	if is == nil {
		return
	}
	var req struct {
		Update struct {
			Labels []map[string]string `json:"labels"`
		} `json:"update"`
		Fields map[string]any `json:"fields"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	j.updates++
	for _, op := range req.Update.Labels {
		if l, ok := op["add"]; ok && !slices.Contains(is.Labels, l) {
			is.Labels = append(is.Labels, l)
		}
		if l, ok := op["remove"]; ok {
			is.Labels = slices.DeleteFunc(is.Labels, func(x string) bool { return x == l })
		}
	}
	for id, v := range req.Fields {
		if is.Fields == nil {
			is.Fields = map[string]any{}
		}
		is.Fields[id] = v
	}
	j.touch(is)
	w.WriteHeader(http.StatusNoContent)
}
