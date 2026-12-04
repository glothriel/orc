package jira_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
)

func TestSubjectLink(t *testing.T) {
	links := jira.NewSubjectLinks("https://acme.atlassian.net/")
	l, ok := links.SubjectLink("jira:DEVOPS-7797")
	require.True(t, ok)
	require.Equal(t, core.Link{Label: "DEVOPS-7797", URL: "https://acme.atlassian.net/browse/DEVOPS-7797", System: "jira", Kind: core.LinkKindIssue}, l)
	l, ok = links.SubjectLink("jira:A1_B-2")
	require.True(t, ok)
	require.Equal(t, "https://acme.atlassian.net/browse/A1_B-2", l.URL)
	for _, s := range []string{"DEVOPS-1", "github:org/repo#1", "jira:", "jira:DEVOPS", "jira:DEVOPS-", "jira:DEVOPS-0", "jira:devops-1", "jira:1A-1", "jira:DEVOPS-1x", "jira:DE VOPS-1", "jira:DEVOPS-1/../x", ""} {
		_, ok := links.SubjectLink(s)
		require.False(t, ok, s)
	}
}
