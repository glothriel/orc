package github_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
)

func TestDescribeEvent(t *testing.T) {
	d := github.EventDescriptions{}
	for _, tc := range []struct {
		f      core.EventFilter
		what   string
		target string
		url    string
	}{
		{core.EventFilter{Type: "github.pr_review_submitted", Match: map[string]any{"pr": "o/r#3"}}, "a review", "o/r#3", "https://github.com/o/r/pull/3"},
		{core.EventFilter{Type: "github.pr_merged"}, "a merge", "", ""},
		{core.EventFilter{Type: "github.issue_closed", Match: map[string]any{"issue": "o/r#4"}}, "a close", "o/r#4", "https://github.com/o/r/issues/4"},
	} {
		got, ok := d.DescribeEvent(tc.f)
		require.True(t, ok, tc.f.Type)
		require.Equal(t, tc.what, got.What)
		require.Equal(t, tc.target, got.Target)
		if tc.url == "" {
			require.Nil(t, got.Link)
		} else {
			require.Equal(t, tc.url, got.Link.URL)
		}
	}
	_, ok := d.DescribeEvent(core.EventFilter{Type: "jira.updated"})
	require.False(t, ok)
}
