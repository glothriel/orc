package nodes_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/nodes"
)

// stubIssues is an in-memory nodes.JiraIssues.
type stubIssues struct {
	labels  map[string][]string
	fields  map[string]map[string]any
	updates int

	lastJQL   string
	lastLimit int
}

func newStubIssues() *stubIssues {
	return &stubIssues{labels: map[string][]string{}, fields: map[string]map[string]any{}}
}

func (s *stubIssues) Labels(_ context.Context, key string) ([]string, error) {
	l, ok := s.labels[key]
	if !ok {
		return nil, errors.New("not found")
	}
	return slices.Clone(l), nil
}

func (s *stubIssues) UpdateLabels(_ context.Context, key string, add, remove []string) error {
	if len(add)+len(remove) == 0 {
		return nil
	}
	s.updates++
	l := slices.DeleteFunc(s.labels[key], func(x string) bool { return slices.Contains(remove, x) })
	s.labels[key] = append(l, add...)
	return nil
}

func (s *stubIssues) SetFields(_ context.Context, key string, fields map[string]any) error {
	if _, ok := s.labels[key]; !ok {
		return errors.New("not found")
	}
	if s.fields[key] == nil {
		s.fields[key] = map[string]any{}
	}
	for k, v := range fields {
		s.fields[key][k] = v
	}
	return nil
}

func TestJiraLabelsExecute(t *testing.T) {
	ctx := context.Background()
	s := newStubIssues()
	s.labels["ABC-1"] = []string{"bug", "orc:a", "orc:b"}
	typ := nodes.NewJiraLabels(jdef("jira.labels"), s)

	attrs := map[string]any{"remove": "orc:*", "add": []any{"orc:c"}}
	out, err := typ.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.labels", attrs))
	require.NoError(t, err)
	declared(t, jdef("jira.labels"), out.Output)
	require.Equal(t, "done", out.Port)
	require.ElementsMatch(t, []string{"bug", "orc:c"}, out.Output["labels"])

	// a repeated run changes nothing
	updates := s.updates
	_, err = typ.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.labels", attrs))
	require.NoError(t, err)
	require.Equal(t, updates, s.updates)

	// explicit issue, a label in both lists stays
	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("jira.labels", map[string]any{"issue": "jira:ABC-1", "remove": []any{"orc:c", "bug"}, "add": "orc:c"}))
	require.NoError(t, err)
	require.Equal(t, []any{"orc:c"}, out.Output["labels"])

	for name, c := range map[string]struct {
		subject string
		attrs   map[string]any
	}{
		"other subject": {"github:org/api#1", map[string]any{"add": "x"}},
		"unknown issue": {"jira:ABC-9", map[string]any{"add": "x"}},
		"bad type":      {"jira:ABC-1", map[string]any{"add": map[string]any{"a": 1}}},
	} {
		_, err = typ.Execute(ctx, intCtx(t, c.subject, nil), spec("jira.labels", c.attrs))
		require.Error(t, err, name)
	}
	_, err = typ.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("jira.labels", map[string]any{"add": "x"}))
	require.ErrorContains(t, err, "no issue")
}

func TestJiraLabelsValidate(t *testing.T) {
	typ := nodes.NewJiraLabels(jdef("jira.labels"), nil)
	for _, a := range []map[string]any{{"add": "a"}, {"issue": "ABC-1", "remove": []any{"a*", "b"}}} {
		require.Empty(t, typ.Validate(spec("jira.labels", a), vc(t)), a)
	}
	for name, a := range map[string]map[string]any{
		"no add/remove": {"issue": "ABC-1"},
		"star not last": {"remove": []any{"a*b"}},
		"bad add type":  {"add": 3},
		"unknown attr":  {"add": "a", "pr": 1},
	} {
		require.NotEmpty(t, typ.Validate(spec("jira.labels", a), vc(t)), name)
	}
	s := spec("jira.labels", map[string]any{"add": "a"})
	s.Workspace = map[string]any{"repo": "org/api"}
	require.NotEmpty(t, typ.Validate(s, vc(t)))
}

func TestJiraFieldsExecute(t *testing.T) {
	ctx := context.Background()
	s := newStubIssues()
	s.labels["ABC-1"] = nil
	typ := nodes.NewJiraFields(jdef("jira.fields"), s)

	out, err := typ.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.fields", map[string]any{"fields": map[string]any{"customfield_1": "v", "Summary": "s"}}))
	require.NoError(t, err)
	declared(t, jdef("jira.fields"), out.Output)
	require.Equal(t, "done", out.Port)
	require.Equal(t, map[string]any{"customfield_1": "v", "Summary": "s"}, out.Output["fields"])
	require.Equal(t, "v", s.fields["ABC-1"]["customfield_1"])

	_, err = typ.Execute(ctx, intCtx(t, "github:org/api#1", nil), spec("jira.fields", map[string]any{"fields": map[string]any{"a": 1}}))
	require.ErrorContains(t, err, "no issue")
	_, err = typ.Execute(ctx, intCtx(t, "jira:ABC-9", nil), spec("jira.fields", map[string]any{"fields": map[string]any{"a": 1}}))
	require.Error(t, err)
	_, err = typ.Execute(ctx, intCtx(t, "jira:ABC-1", nil), spec("jira.fields", map[string]any{"fields": "{{nope.x}}"}))
	require.Error(t, err)
}

func TestJiraFieldsValidate(t *testing.T) {
	typ := nodes.NewJiraFields(jdef("jira.fields"), nil)
	require.Empty(t, typ.Validate(spec("jira.fields", map[string]any{"fields": map[string]any{"a": 1}}), vc(t)))
	for name, a := range map[string]map[string]any{
		"missing":      {},
		"empty":        {"fields": map[string]any{}},
		"not a map":    {"fields": "x"},
		"unknown attr": {"fields": map[string]any{"a": 1}, "add": "x"},
	} {
		probs := typ.Validate(spec("jira.fields", a), vc(t))
		require.NotEmpty(t, probs, name)
		require.False(t, strings.Contains(probs[0].Message, "%!"), name)
	}
}
