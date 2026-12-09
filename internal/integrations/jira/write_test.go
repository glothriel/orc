package jira_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/jira/fake"
)

func writeEnv(t *testing.T) *env {
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do", "keep", "old")
	e.fj.AddEditField(fake.EditField{ID: "summary", Name: "Summary", Type: "string"})
	e.fj.AddEditField(fake.EditField{ID: "customfield_1", Name: "Notes", Type: "doc"})
	e.fj.AddEditField(fake.EditField{ID: "customfield_2", Name: "Team", Type: "option", Allowed: []string{"a", "b"}})
	e.fj.AddEditField(fake.EditField{ID: "customfield_3", Name: "Team", Type: "string"})
	e.fj.AddEditField(fake.EditField{ID: "priority", Name: "Priority", Type: "priority"})
	return e
}

func TestAddComment(t *testing.T) {
	e := writeEnv(t)
	id, err := e.c.AddComment(context.Background(), "ABC-1", "hello", "m1")
	require.NoError(t, err)
	is, _ := e.fj.Issue("ABC-1")
	require.Len(t, is.Comments, 1)
	require.Equal(t, id, is.Comments[0].ID)
	require.Equal(t, "hello", is.Comments[0].Text)
	// the marker makes it a comment of orc: upsert finds and updates it
	_, err = jira.NewComments(e.c).Upsert(context.Background(), core.CommentSpec{Target: "ABC-1", Marker: "m1", Body: "again"})
	require.NoError(t, err)
	is, _ = e.fj.Issue("ABC-1")
	require.Len(t, is.Comments, 1)
	require.Equal(t, "again", is.Comments[0].Text)
	_, err = e.c.AddComment(context.Background(), "ABC-9", "x", "m")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestUpdateLabels(t *testing.T) {
	e := writeEnv(t)
	ctx := context.Background()
	require.NoError(t, e.c.UpdateLabels(ctx, "ABC-1", nil, nil))
	require.Zero(t, e.fj.Updates())
	require.NoError(t, e.c.UpdateLabels(ctx, "ABC-1", []string{"new"}, []string{"old"}))
	is, _ := e.fj.Issue("ABC-1")
	require.Equal(t, []string{"keep", "new"}, is.Labels)
	require.Equal(t, 1, e.fj.Updates())
}

func TestEditMeta(t *testing.T) {
	e := writeEnv(t)
	many := make([]string, 30)
	for i := range many {
		many[i] = "v"
	}
	e.fj.AddEditField(fake.EditField{ID: "customfield_9", Name: "Many", Type: "option", Allowed: many})
	meta, err := e.c.EditMeta(context.Background(), "ABC-1")
	require.NoError(t, err)
	by := map[string]jira.EditableField{}
	for _, f := range meta {
		by[f.ID] = f
	}
	require.Equal(t, jira.EditableField{ID: "customfield_2", Name: "Team", Type: "option", Allowed: []string{"a", "b"}}, by["customfield_2"])
	require.Len(t, by["customfield_9"].Allowed, 20)
	require.True(t, by["customfield_9"].Truncated)
	_, err = e.c.EditMeta(context.Background(), "ABC-9")
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestEditFields(t *testing.T) {
	e := writeEnv(t)
	ctx := context.Background()

	require.NoError(t, e.c.EditFields(ctx, "ABC-1", map[string]any{
		"Notes": "line1\n\nline2", "summary": "S", "Priority": map[string]any{"name": "High"},
	}, []string{"customfield_1", "summary", "priority"}))
	is, _ := e.fj.Issue("ABC-1")
	require.Equal(t, "S", is.Fields["summary"])
	require.Equal(t, "doc", is.Fields["customfield_1"].(map[string]any)["type"])
	require.Equal(t, map[string]any{"name": "High"}, is.Fields["priority"])

	require.NoError(t, e.c.EditAnyFields(ctx, "ABC-1", map[string]any{"Priority": "y"}))

	before := e.fj.Updates()
	require.ErrorContains(t, e.c.EditFields(ctx, "ABC-1", map[string]any{"summary": "x"}, nil), "not allowed")
	require.ErrorContains(t, e.c.EditFields(ctx, "ABC-1", map[string]any{"summary": "x"}, []string{}), "not allowed")
	err := e.c.EditFields(ctx, "ABC-1", map[string]any{"Team": "x"}, nil)
	require.ErrorContains(t, err, "ambiguous")
	require.ErrorContains(t, err, "customfield_2")
	require.ErrorContains(t, err, "customfield_3")
	require.ErrorContains(t, e.c.EditFields(ctx, "ABC-1", map[string]any{"Nope": 1}, nil), "no editable field")
	require.ErrorContains(t, e.c.EditFields(ctx, "ABC-1", map[string]any{"Notes": 5}, []string{"customfield_1"}), "takes text")

	allowed := []string{"summary"}
	err = e.c.EditFields(ctx, "ABC-1", map[string]any{"summary": "ok", "Priority": "x"}, allowed)
	require.ErrorContains(t, err, "not allowed")
	require.Equal(t, before, e.fj.Updates(), "nothing is sent")
	require.NoError(t, e.c.EditFields(ctx, "ABC-1", map[string]any{"Summary": "ok"}, allowed))
	is, _ = e.fj.Issue("ABC-1")
	require.Equal(t, "ok", is.Fields["summary"])
}
