package jira_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
)

func TestIssuesAdapter(t *testing.T) {
	ctx := context.Background()
	e := writeEnv(t)
	is := jira.NewIssues(e.c, "")

	require.NoError(t, is.UpdateLabels(ctx, "ABC-1", []string{"c"}, []string{"old"}))
	l, err := is.Labels(ctx, "ABC-1")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"keep", "c"}, l)

	require.NoError(t, is.SetFields(ctx, "ABC-1", map[string]any{"summary": "x"}))
	got, _ := e.fj.Issue("ABC-1")
	require.Equal(t, "x", got.Fields["summary"])

	_, err = is.Labels(ctx, "ABC-9")
	require.Error(t, err)
}

func TestIssuesAdapterScope(t *testing.T) {
	ctx := context.Background()
	e := readEnv(t)

	scoped := jira.NewIssues(e.c, "project = ABC")
	d, err := scoped.Issue(ctx, "ABC-1", nil)
	require.NoError(t, err)
	require.Equal(t, "First", d.Summary)
	_, err = scoped.Issue(ctx, "XYZ-1", nil)
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = scoped.Issue(ctx, "ABC-99", nil)
	require.ErrorIs(t, err, core.ErrNotFound)
	_, _, err = scoped.Comments(ctx, "XYZ-1", 10)
	require.Error(t, err)

	page, err := scoped.Search(ctx, "", "", nil, 10)
	require.NoError(t, err)
	require.Len(t, page.Issues, 2)
	page, err = scoped.Search(ctx, "project = XYZ", "", nil, 10)
	require.NoError(t, err)
	require.Empty(t, page.Issues, "a search cannot leave the scope")

	open := jira.NewIssues(e.c, "")
	d, err = open.Issue(ctx, "XYZ-1", nil)
	require.NoError(t, err)
	require.Equal(t, "Other", d.Summary)
	page, err = open.Search(ctx, "project = XYZ", "", nil, 10)
	require.NoError(t, err)
	require.Len(t, page.Issues, 1)
}
