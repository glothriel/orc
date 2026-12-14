package nodes_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/nodes"
)

// The read side of stubIssues: issues are the keys of labels.
func (s *stubIssues) Issue(_ context.Context, key string, fields []string) (core.JiraIssueDetail, error) {
	if _, ok := s.labels[key]; !ok {
		return core.JiraIssueDetail{}, errors.New("not found")
	}
	d := core.JiraIssueDetail{Key: key, Summary: "S " + key, Labels: s.labels[key]}
	for _, f := range fields {
		if d.Fields == nil {
			d.Fields = map[string]any{}
		}
		d.Fields[f] = 1
	}
	return d, nil
}

func (s *stubIssues) Comments(context.Context, string, int) ([]core.JiraIssueComment, int, error) {
	return nil, 0, nil
}

func (s *stubIssues) Search(_ context.Context, jql, order string, fields []string, limit int) (core.JiraSearchPage, error) {
	s.lastJQL, s.lastLimit = jql, limit
	if jql == "boom" {
		return core.JiraSearchPage{}, errors.New("bad jql")
	}
	page := core.JiraSearchPage{}
	for k := range s.labels {
		page.Issues = append(page.Issues, core.JiraIssueSummary{Key: k})
	}
	if limit < len(page.Issues) {
		page.Issues, page.NextPageToken = page.Issues[:limit], "next"
	}
	return page, nil
}

func TestJiraIssueExecute(t *testing.T) {
	ctx := context.Background()
	s := newStubIssues()
	s.labels["ABC-1"] = []string{"bug"}
	typ := nodes.NewJiraIssue(jdef("jira.issue"), s)

	out, err := typ.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.issue", map[string]any{"fields": []any{"Story Points"}}))
	require.NoError(t, err)
	declared(t, jdef("jira.issue"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, "ABC-1", out.Output["key"])
	require.Equal(t, "S ABC-1", out.Output["summary"])
	require.Equal(t, map[string]any{"Story Points": float64(1)}, out.Output["fields"])
	require.Equal(t, []any{}, out.Output["comments"])

	_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("jira.issue", map[string]any{"issue": "ABC-9"}))
	require.Error(t, err)

	require.Empty(t, typ.Validate(spec("jira.issue", map[string]any{"issue": "ABC-1", "fields": []any{"a"}}), vc(t)))
	require.NotEmpty(t, typ.Validate(spec("jira.issue", map[string]any{"fields": "a"}), vc(t)))
	require.NotEmpty(t, typ.Validate(spec("jira.issue", map[string]any{"x": 1}), vc(t)))
}

func TestJiraSearchExecute(t *testing.T) {
	ctx := context.Background()
	s := newStubIssues()
	s.labels["ABC-1"], s.labels["ABC-2"] = nil, nil
	typ := nodes.NewJiraSearch(jdef("jira.search"), s)

	out, err := typ.Execute(ctx, intCtx(t, "", nil), spec("jira.search", map[string]any{"jql": "labels = x"}))
	require.NoError(t, err)
	declared(t, jdef("jira.search"), out.Output)
	require.Len(t, out.Output["issues"], 2)
	require.Equal(t, false, out.Output["truncated"])
	require.Equal(t, 50, s.lastLimit)

	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("jira.search", map[string]any{"jql": "x", "limit": 1}))
	require.NoError(t, err)
	require.Len(t, out.Output["issues"], 1)
	require.Equal(t, true, out.Output["truncated"])

	for name, a := range map[string]map[string]any{
		"limit too big": {"jql": "x", "limit": 101},
		"bad order":     {"jql": "x", "order": "random"},
		"jira error":    {"jql": "boom"},
	} {
		_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("jira.search", a))
		require.Error(t, err, name)
	}

	require.Empty(t, typ.Validate(spec("jira.search", map[string]any{"jql": "x", "limit": 100, "order": "key", "fields": []any{"a"}}), vc(t)))
	for name, a := range map[string]map[string]any{
		"no jql":    {},
		"limit 0":   {"jql": "x", "limit": 0},
		"limit 101": {"jql": "x", "limit": 101},
		"order":     {"jql": "x", "order": "z"},
	} {
		require.NotEmpty(t, typ.Validate(spec("jira.search", a), vc(t)), name)
	}
}
