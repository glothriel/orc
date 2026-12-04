package github_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
)

func TestSubjectLink(t *testing.T) {
	l, ok := github.SubjectLinks{}.SubjectLink("github:org/repo#12")
	require.True(t, ok)
	require.Equal(t, core.Link{Label: "org/repo#12", URL: "https://github.com/org/repo/issues/12", System: "github", Kind: core.LinkKindIssue}, l)
	for _, s := range []string{"ABC-1", "jira:ABC-1", "github:org/repo", "github:repo#1", "github:a/b/c#1", "github:org/repo#x", "github:org/repo#0", "github:/repo#1", ""} {
		_, ok := github.SubjectLinks{}.SubjectLink(s)
		require.False(t, ok, s)
	}
}
