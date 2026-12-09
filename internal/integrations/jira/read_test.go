package jira_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
)

func readEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do", "bug")
	e.fj.SetText("ABC-1", "First", "Line one\n\nLine two")
	e.fj.SetField("ABC-1", "issuetype", "Issue Type", map[string]any{"name": "Bug"})
	e.fj.SetField("ABC-1", "customfield_10001", "Story Points", 5)
	e.fj.SetField("ABC-1", "customfield_10002", "Story Planning", "")
	e.fj.SetField("ABC-1", "assignee", "Assignee", map[string]any{"displayName": "Ann"})
	e.fj.AddIssue("ABC-2", "Done")
	e.fj.SetText("ABC-2", "Second", "")
	e.fj.AddIssue("XYZ-1", "To Do")
	e.fj.SetText("XYZ-1", "Other", "secret")
	return e
}

func TestSearch(t *testing.T) {
	ctx := context.Background()
	e := readEnv(t)

	page, err := e.c.Search(ctx, "project = ABC", "labels = bug", "updated", []string{"customfield_10001"}, 10, "")
	require.NoError(t, err)
	require.Len(t, page.Issues, 1)
	is := page.Issues[0]
	require.Equal(t, "ABC-1", is.Key)
	require.Equal(t, "First", is.Summary)
	require.Equal(t, "To Do", is.Status)
	require.Equal(t, []string{"bug"}, is.Labels)
	require.NotEmpty(t, is.Updated)
	require.EqualValues(t, 5, is.Fields["customfield_10001"])

	page, err = e.c.Search(ctx, "project = ABC", "", "", nil, 1, "")
	require.NoError(t, err)
	require.Len(t, page.Issues, 1)
	require.NotEmpty(t, page.NextPageToken)
	next, err := e.c.Search(ctx, "project = ABC", "", "", nil, 1, page.NextPageToken)
	require.NoError(t, err)
	require.Equal(t, "ABC-2", next.Issues[0].Key)
	require.Empty(t, next.NextPageToken)

	// empty scope: no restriction
	page, err = e.c.Search(ctx, "", "project = XYZ", "", nil, 0, "")
	require.NoError(t, err)
	require.Len(t, page.Issues, 1)

	_, err = e.c.Search(ctx, "project = ABC", "a ) OR (b", "", nil, 5, "")
	require.Error(t, err)
	_, err = e.c.Search(ctx, "project = ABC", "", "random", nil, 5, "")
	require.Error(t, err)
}

func TestIssue(t *testing.T) {
	ctx := context.Background()
	e := readEnv(t)

	d, err := e.c.Issue(ctx, "project = ABC", "ABC-1", []string{"story points", "customfield_10001", "Story Planning"})
	require.NoError(t, err)
	require.Equal(t, "ABC-1", d.Key)
	require.Equal(t, "First", d.Summary)
	require.Equal(t, "Line one\nLine two", d.Description)
	require.Equal(t, "Bug", d.Type)
	require.Equal(t, "Ann", d.Assignee)
	require.Equal(t, []string{"bug"}, d.Labels)
	require.Empty(t, d.Priority)
	require.EqualValues(t, 5, d.Fields["story points"])
	require.EqualValues(t, 5, d.Fields["customfield_10001"])
	require.NotContains(t, d.Fields, "Story Planning", "empty fields are left out")

	d, err = e.c.Issue(ctx, "", "XYZ-1", nil) // empty scope
	require.NoError(t, err)
	require.Equal(t, "secret", d.Description)

	_, err = e.c.Issue(ctx, "project = ABC", "XYZ-1", nil)
	require.ErrorIs(t, err, core.ErrNotFound)
	outOfScope := err.Error()
	_, err = e.c.Issue(ctx, "project = ABC", "ABC-99", nil)
	require.ErrorIs(t, err, core.ErrNotFound)
	require.Equal(t, strings.ReplaceAll(outOfScope, "XYZ-1", "ABC-99"), err.Error())
}

func TestIssueUnknownFieldName(t *testing.T) {
	e := readEnv(t)
	_, err := e.c.Issue(context.Background(), "", "ABC-1", []string{"Story Point"})
	require.Error(t, err)
	require.Contains(t, err.Error(), `unknown field "Story Point"`)
	require.Contains(t, err.Error(), "Story Points")
}

func TestComments(t *testing.T) {
	ctx := context.Background()
	e := readEnv(t)
	e.fj.AddComment("ABC-1", "alice", "one")
	e.fj.AddComment("ABC-1", "bob", "two")
	e.fj.AddComment("ABC-1", "carol", "three")
	_, err := jira.NewComments(e.c).Upsert(ctx, core.CommentSpec{Target: "ABC-1", Marker: "agent", Body: "from orc"})
	require.NoError(t, err)
	e.fj.AddComment("XYZ-1", "alice", "hidden")

	cs, total, err := e.c.Comments(ctx, "project = ABC", "ABC-1", 0, 3)
	require.NoError(t, err)
	require.Equal(t, 4, total)
	require.Len(t, cs, 3)
	require.Equal(t, "alice", cs[0].Author)
	require.Equal(t, "one", cs[0].Text)
	require.NotEmpty(t, cs[0].Created)
	require.False(t, cs[0].Orc)

	cs, _, err = e.c.Comments(ctx, "project = ABC", "ABC-1", 3, 3)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	require.True(t, cs[0].Orc)
	require.Equal(t, "from orc", cs[0].Text)

	// empty scope reads any issue
	cs, _, err = e.c.Comments(ctx, "", "XYZ-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, cs, 1)

	// an out-of-scope key reads no comments
	cs, _, err = e.c.Comments(ctx, "project = ABC", "XYZ-1", 0, 10)
	require.ErrorIs(t, err, core.ErrNotFound)
	require.Empty(t, cs)
	_, _, err = e.c.Comments(ctx, "project = ABC", "ABC-99", 0, 10)
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestCapJSON(t *testing.T) {
	out, err := jira.CapJSON(map[string]string{"a": "b"}, 100)
	require.NoError(t, err)
	require.Equal(t, `{"a":"b"}`, out)

	out, err = jira.CapJSON(map[string]string{"a": strings.Repeat("é", 100)}, 50)
	require.NoError(t, err)
	require.LessOrEqual(t, len(out), 50)
	require.True(t, strings.HasSuffix(out, "[truncated]"))
	require.True(t, utf8Valid(out))
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "") == s }
