package jira_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
)

func TestDescribeEvent(t *testing.T) {
	d := jira.NewEventDescriptions("https://j.example/")
	const url = "https://j.example/browse/PROJ-1"
	for name, tc := range map[string]struct {
		typ    string
		match  map[string]any
		what   string
		target string
		url    string
	}{
		"issue":        {"jira.comment_added", map[string]any{"issue": "PROJ-1"}, "a comment", "PROJ-1", url},
		"subject":      {"jira.comment_added", map[string]any{"subject": "jira:PROJ-1"}, "a comment", "PROJ-1", url},
		"issue wins":   {"jira.status_changed", map[string]any{"issue": "PROJ-1", "subject": "jira:PROJ-2"}, "a status change", "PROJ-1", url},
		"one in list":  {"jira.label_added", map[string]any{"issue": []any{"PROJ-1"}}, "a label", "PROJ-1", url},
		"strings list": {"jira.label_removed", map[string]any{"issue": []string{"PROJ-1"}}, "a label removal", "PROJ-1", url},
		"several":      {"jira.comment_added", map[string]any{"issue": []any{"PROJ-1", "PROJ-2"}}, "a comment", "", ""},
		"empty list":   {"jira.comment_added", map[string]any{"issue": []any{}}, "a comment", "", ""},
		"empty":        {"jira.comment_added", map[string]any{"issue": ""}, "a comment", "", ""},
		"non-string":   {"jira.comment_added", map[string]any{"issue": 5}, "a comment", "", ""},
		"list non-str": {"jira.comment_added", map[string]any{"issue": []any{5}}, "a comment", "", ""},
		"invalid":      {"jira.comment_added", map[string]any{"issue": "proj-1"}, "a comment", "", ""},
		"bad subject":  {"jira.comment_added", map[string]any{"subject": "github:PROJ-1"}, "a comment", "", ""},
		"no match":     {"jira.comment_added", nil, "a comment", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := d.DescribeEvent(core.EventFilter{Type: tc.typ, Match: tc.match})
			require.True(t, ok)
			require.Equal(t, tc.what, got.What)
			require.Equal(t, tc.target, got.Target)
			if tc.url == "" {
				require.Nil(t, got.Link)
				return
			}
			require.Equal(t, tc.url, got.Link.URL)
			require.Equal(t, "jira", got.Link.System)
			require.Equal(t, core.LinkKindIssue, got.Link.Kind)
		})
	}
	_, ok := d.DescribeEvent(core.EventFilter{Type: "github.pr_merged", Match: map[string]any{"issue": "PROJ-1"}})
	require.False(t, ok)
}
