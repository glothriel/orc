// Package fake is an in-memory Jira Cloud: it implements the comment
// boundary directly and serves the REST endpoints used by the Jira client
// and source over httptest, on the same state. Tests add labels, status
// changes and comments.
package fake

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// Comment is an issue comment: Body is the ADF document as written
// (served as is), Text its plain text without orc's marker link.
type Comment struct {
	ID        string
	AccountID string
	Body      any
	Text      string
	Created   time.Time
}

// Issue is the state of an issue; Description is plain text (served as
// ADF paragraphs).
type Issue struct {
	Key         string
	Summary     string
	Description string
	Labels      []string
	Status      string
	Comments    []Comment
	// Fields are the values set through the REST API by field ID (and by
	// SetField).
	Fields map[string]any
	// FieldNames are the names of Fields set by SetField, served in the
	// "names" of a read with expand=names.
	FieldNames map[string]string
	Updated    time.Time
}

// Jira is the fake.
type Jira struct {
	mu       sync.Mutex
	clock    core.Clock
	email    string
	token    string
	bot      string
	nextID   int
	issues   map[string]*Issue
	editable []EditField
	// Updates counts the PUT requests that changed an issue.
	updates int
	srv     *httptest.Server
	baseURL string
	// webhook delivery (SetWebhook)
	hookURL string
	hooks   sync.WaitGroup
}

// New returns an empty fake; bot is the account ID used by the comment
// boundary; email and token, when set, are required by the server.
func New(clock core.Clock, bot, email, token string) *Jira {
	return &Jira{clock: clock, bot: bot, email: email, token: token, nextID: 10000, issues: map[string]*Issue{}, baseURL: "https://jira.test"}
}

func (j *Jira) touch(is *Issue) { is.Updated = j.clock.Now(); j.notifyLocked(is) }

// AddIssue creates an issue with a status.
func (j *Jira) AddIssue(key, status string, labels ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := &Issue{Key: key, Status: status, Labels: append([]string{}, labels...)}
	j.touch(is)
	j.issues[key] = is
}

// SetText sets the summary and the description of an issue.
func (j *Jira) SetText(key, summary, description string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := j.issues[key]
	is.Summary, is.Description = summary, description
	j.touch(is)
}

// SetField sets an extra field of an issue by id, with its name (for
// example "issuetype", "Issue Type"); the value is served as given.
func (j *Jira) SetField(key, id, name string, value any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := j.issues[key]
	if is.Fields == nil {
		is.Fields = map[string]any{}
	}
	if is.FieldNames == nil {
		is.FieldNames = map[string]string{}
	}
	is.Fields[id], is.FieldNames[id] = value, name
	j.touch(is)
}

// AddLabel adds a label.
func (j *Jira) AddLabel(key, label string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := j.issues[key]
	is.Labels = append(is.Labels, label)
	j.touch(is)
}

// RemoveLabel removes a label.
func (j *Jira) RemoveLabel(key, label string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := j.issues[key]
	kept := []string{}
	for _, l := range is.Labels {
		if l != label {
			kept = append(kept, l)
		}
	}
	is.Labels = kept
	j.touch(is)
}

// SetStatus changes the status.
func (j *Jira) SetStatus(key, status string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is := j.issues[key]
	is.Status = status
	j.touch(is)
}

// AddComment adds a comment by an account and returns its ID.
func (j *Jira) AddComment(key, accountID, text string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.addCommentLocked(j.issues[key], accountID, doc(text)).ID
}

func (j *Jira) addCommentLocked(is *Issue, accountID string, body any) Comment {
	j.nextID++
	c := Comment{ID: fmt.Sprint(j.nextID), AccountID: accountID, Body: body, Text: textOf(body), Created: j.clock.Now()}
	is.Comments = append(is.Comments, c)
	j.touch(is)
	return c
}

// EditField is a field the fake lists in editmeta; Allowed are the names
// of its allowed values.
type EditField struct {
	ID, Name, Type string
	Allowed        []string
}

// AddEditField makes a field editable on every issue.
func (j *Jira) AddEditField(f EditField) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.editable = append(j.editable, f)
}

// Updates is the number of issue updates (PUT /issue/{key}) received.
func (j *Jira) Updates() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.updates
}

// Issue returns a copy of an issue.
func (j *Jira) Issue(key string) (Issue, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is, ok := j.issues[key]
	if !ok {
		return Issue{}, false
	}
	c := *is
	c.Labels = append([]string(nil), is.Labels...)
	c.Comments = append([]Comment(nil), is.Comments...)
	c.Fields = map[string]any{}
	for k, v := range is.Fields {
		c.Fields[k] = v
	}
	return c, true
}

// Server returns the HTTP server of the fake (started on first use).
func (j *Jira) Server() *httptest.Server {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.srv == nil {
		j.srv = httptest.NewServer(j.handler())
		j.baseURL = j.srv.URL
	}
	return j.srv
}

// Close stops the server and waits for webhook deliveries.
func (j *Jira) Close() {
	j.mu.Lock()
	srv := j.srv
	j.srv = nil
	j.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	j.hooks.Wait()
}

// Upsert writes the comment or updates the one carrying the marker.
func (j *Jira) Upsert(_ context.Context, spec core.CommentSpec) (core.Comment, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	is, ok := j.issues[spec.Target]
	if !ok {
		return core.Comment{}, fmt.Errorf("issue %s: %w", spec.Target, core.ErrNotFound)
	}
	body := withMarker(doc(strings.TrimSpace(spec.Body)), spec.Marker)
	for i, c := range is.Comments {
		if markerOf(c.Body) == spec.Marker {
			is.Comments[i].Body, is.Comments[i].Text = body, textOf(body)
			return j.comment(spec.Target, c.ID), nil
		}
	}
	c := j.addCommentLocked(is, j.bot, body)
	return j.comment(spec.Target, c.ID), nil
}

func (j *Jira) comment(key, id string) core.Comment {
	return core.Comment{ID: id, URL: fmt.Sprintf("%s/browse/%s?focusedCommentId=%s", j.baseURL, key, id)}
}
