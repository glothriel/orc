package jira_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/jira"
)

func TestIssuesAdapter(t *testing.T) {
	ctx := context.Background()
	e := writeEnv(t)
	is := jira.NewIssues(e.c)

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
