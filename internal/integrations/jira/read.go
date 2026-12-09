package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"orc/internal/core"
)

const (
	// MaxSearchLimit is the most issues one Search returns (the tools cap
	// lower, at 50).
	MaxSearchLimit = 100
	// MaxAnswerBytes is the cap of a JSON answer of a tool.
	MaxAnswerBytes = 100 << 10
	// maxCommentsPage is the most comments one Comments call returns.
	maxCommentsPage = 100

	truncatedNote = "\n[truncated]"
)

// capText cuts s to at most max bytes (note included) at a rune boundary,
// ending with a note when it was cut.
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max - len(truncatedNote)
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncatedNote
}

// CapJSON encodes v as JSON and cuts the text over max bytes with a note.
func CapJSON(v any, max int) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode answer: %w", err)
	}
	return capText(string(b), max), nil
}

type apiIssue struct {
	Key    string            `json:"key"`
	Fields map[string]any    `json:"fields"`
	Names  map[string]string `json:"names"`
}

// Search runs jql within scope (empty scope allowed) and returns a page of
// issues with the fixed fields plus fields (ids). order is "" or one of
// updated, created, key; limit is capped at MaxSearchLimit.
func (c *Client) Search(ctx context.Context, scope, jql, order string, fields []string, limit int, pageToken string) (core.JiraSearchPage, error) {
	q, err := Scoped(scope, jql)
	if err != nil {
		return core.JiraSearchPage{}, err
	}
	if order != "" {
		f, err := Order(order)
		if err != nil {
			return core.JiraSearchPage{}, err
		}
		dir := " DESC"
		if f == "key" {
			dir = " ASC"
		}
		q += " ORDER BY " + f + dir
	}
	if limit <= 0 || limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	req := map[string]any{
		"jql":        q,
		"fields":     append([]string{"summary", "status", "labels", "updated"}, fields...),
		"maxResults": limit,
	}
	if pageToken != "" {
		req["nextPageToken"] = pageToken
	}
	var res struct {
		Issues        []apiIssue `json:"issues"`
		NextPageToken string     `json:"nextPageToken"`
	}
	if err := c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", req, &res); err != nil {
		return core.JiraSearchPage{}, err
	}
	page := core.JiraSearchPage{Issues: []core.JiraIssueSummary{}, NextPageToken: res.NextPageToken}
	for _, is := range res.Issues {
		s := core.JiraIssueSummary{
			Key:     is.Key,
			Summary: str(is.Fields["summary"]),
			Status:  named(is.Fields["status"]),
			Labels:  strs(is.Fields["labels"]),
			Updated: str(is.Fields["updated"]),
		}
		for _, id := range fields {
			if v := plain(is.Fields[id]); !empty(v) {
				if s.Fields == nil {
					s.Fields = map[string]any{}
				}
				s.Fields[id] = v
			}
		}
		page.Issues = append(page.Issues, s)
	}
	return page, nil
}

func errOutOfScope(key string) error {
	return fmt.Errorf("issue %s does not exist or is out of scope: %w", key, core.ErrNotFound)
}

// inScope checks that key is an issue of scope by a scoped search, so a
// missing key and an out-of-scope key give the same error.
func (c *Client) inScope(ctx context.Context, scope, key string) error {
	q, err := KeyInScope(scope, key)
	if err != nil {
		return err
	}
	var res struct {
		Issues []apiIssue `json:"issues"`
	}
	req := map[string]any{"jql": q, "fields": []string{"summary"}, "maxResults": 1}
	if err := c.do(ctx, http.MethodPost, "/rest/api/3/search/jql", req, &res); err != nil {
		return err
	}
	if len(res.Issues) == 0 {
		return errOutOfScope(key)
	}
	return nil
}

// Issue reads an issue of scope (empty scope allowed): the fixed set plus
// fields, each an id or a name of a field of the issue.
func (c *Client) Issue(ctx context.Context, scope, key string, fields []string) (core.JiraIssueDetail, error) {
	if err := c.inScope(ctx, scope, key); err != nil {
		return core.JiraIssueDetail{}, err
	}
	var is apiIssue
	path := "/rest/api/3/issue/" + url.PathEscape(key) + "?expand=names&fields=*all"
	if err := c.do(ctx, http.MethodGet, path, nil, &is); err != nil {
		if isNotFound(err) {
			return core.JiraIssueDetail{}, errOutOfScope(key)
		}
		return core.JiraIssueDetail{}, err
	}
	f := is.Fields
	d := core.JiraIssueDetail{
		Key:         is.Key,
		Summary:     str(f["summary"]),
		Description: TextOf(f["description"]),
		Status:      named(f["status"]),
		Type:        named(f["issuetype"]),
		Priority:    named(f["priority"]),
		Labels:      strs(f["labels"]),
		Components:  namedList(f["components"]),
		FixVersions: namedList(f["fixVersions"]),
		Assignee:    named(f["assignee"]),
		Reporter:    named(f["reporter"]),
		Parent:      keyOf(f["parent"]),
		Subtasks:    keysOf(f["subtasks"]),
		Links:       links(f["issuelinks"]),
		Created:     str(f["created"]),
		Updated:     str(f["updated"]),
	}
	for _, want := range fields {
		id, err := resolveIssueField(want, is.Names, f)
		if err != nil {
			return core.JiraIssueDetail{}, err
		}
		if v := plain(f[id]); !empty(v) {
			if d.Fields == nil {
				d.Fields = map[string]any{}
			}
			d.Fields[want] = v
		}
	}
	return d, nil
}

func isNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusNotFound
}

// resolveIssueField returns the field id for want, an id or a name (compared
// without case) of a field of the issue. An unknown name errors with the
// closest names.
func resolveIssueField(want string, names map[string]string, values map[string]any) (string, error) {
	if _, ok := values[want]; ok {
		return want, nil
	}
	if _, ok := names[want]; ok {
		return want, nil
	}
	var ids []string
	for id, n := range names {
		if strings.EqualFold(n, want) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		all := make([]string, 0, len(names))
		for _, n := range names {
			all = append(all, n)
		}
		return "", fmt.Errorf("unknown field %q: closest names: %s", want, strings.Join(closest(want, all, 5), ", "))
	}
	return "", fmt.Errorf("field name %q is ambiguous: use one of the ids %s", want, strings.Join(ids, ", "))
}

// closest returns up to n of names nearest to want: names containing it
// first, then by edit distance.
func closest(want string, names []string, n int) []string {
	w := strings.ToLower(want)
	type scored struct {
		name  string
		score int
	}
	seen := map[string]bool{}
	var sc []scored
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		l := strings.ToLower(name)
		s := levenshtein(w, l)
		if w != "" && (strings.Contains(l, w) || strings.Contains(w, l)) {
			s -= 1000
		}
		sc = append(sc, scored{name, s})
	}
	sort.Slice(sc, func(i, j int) bool {
		if sc[i].score != sc[j].score {
			return sc[i].score < sc[j].score
		}
		return sc[i].name < sc[j].name
	})
	var out []string
	for i := 0; i < len(sc) && i < n; i++ {
		out = append(out, sc[i].name)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

// Comments returns the comments of an issue of scope (empty scope allowed),
// limit of them from start (limit at most 100), and the total count.
func (c *Client) Comments(ctx context.Context, scope, key string, start, limit int) ([]core.JiraIssueComment, int, error) {
	if err := c.inScope(ctx, scope, key); err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > maxCommentsPage {
		limit = maxCommentsPage
	}
	start = max(start, 0)
	var page struct {
		Total    int `json:"total"`
		Comments []struct {
			Author  account `json:"author"`
			Created string  `json:"created"`
			Body    any     `json:"body"`
		} `json:"comments"`
	}
	path := fmt.Sprintf("/rest/api/3/issue/%s/comment?startAt=%d&maxResults=%d", url.PathEscape(key), start, limit)
	if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
		if isNotFound(err) {
			return nil, 0, errOutOfScope(key)
		}
		return nil, 0, err
	}
	out := make([]core.JiraIssueComment, 0, len(page.Comments))
	for _, cm := range page.Comments {
		author := cm.Author.DisplayName
		if author == "" {
			author = cm.Author.AccountID
		}
		out = append(out, core.JiraIssueComment{
			Author: author, Created: cm.Created, Text: TextOf(cm.Body), Orc: markerOf(cm.Body) != "",
		})
	}
	return out, page.Total, nil
}

func str(v any) string { s, _ := v.(string); return s }

// named returns the name (or displayName, or value) of a Jira object.
func named(v any) string {
	m, _ := v.(map[string]any)
	for _, k := range []string{"displayName", "name", "value"} {
		if s := str(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func strs(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, e := range l {
		if s := str(e); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func namedList(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, e := range l {
		if s := named(e); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func keyOf(v any) string { m, _ := v.(map[string]any); return str(m["key"]) }

func keysOf(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, e := range l {
		if k := keyOf(e); k != "" {
			out = append(out, k)
		}
	}
	return out
}

// links renders issue links as "<relation> KEY".
func links(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, e := range l {
		m, _ := e.(map[string]any)
		t, _ := m["type"].(map[string]any)
		if k := keyOf(m["outwardIssue"]); k != "" {
			out = append(out, strings.TrimSpace(str(t["outward"])+" "+k))
		} else if k := keyOf(m["inwardIssue"]); k != "" {
			out = append(out, strings.TrimSpace(str(t["inward"])+" "+k))
		}
	}
	return out
}

// plain turns a field value into plain data: ADF into text, objects into
// their name, lists elementwise.
func plain(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x["type"] == "doc" {
			return TextOf(x)
		}
		if n := named(x); n != "" {
			return n
		}
		return x
	case []any:
		out := make([]any, 0, len(x))
		for _, e := range x {
			if p := plain(e); !empty(p) {
				out = append(out, p)
			}
		}
		return out
	}
	return v
}

func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}
