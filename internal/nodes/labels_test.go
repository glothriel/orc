package nodes_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/nodes"
)

func TestGitHubLabelsExecute(t *testing.T) {
	ctx := context.Background()
	f := newIntFixture()
	n := f.gh.AddPR("org/api", "h", "main", "t")
	require.NoError(t, f.gh.Add(ctx, "org/api", n, []string{"bug", "stage:a", "stage:b"}))
	typ := nodes.NewGitHubLabels(ghdef("github.labels"), f.gh)
	ws := map[string]any{"repo": "org/api"}

	attrs := map[string]any{"pr": "#" + fmt.Sprint(n), "remove": "stage:*", "add": []any{"stage:c"}}
	out, err := typ.Execute(ctx, intCtx(t, "", ws), spec("github.labels", attrs))
	require.NoError(t, err)
	declared(t, ghdef("github.labels"), out.Output)
	require.Equal(t, "done", out.Port)
	require.ElementsMatch(t, []string{"bug", "stage:c"}, out.Output["labels"])

	// a repeated run changes nothing
	out, err = typ.Execute(ctx, intCtx(t, "", ws), spec("github.labels", attrs))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"bug", "stage:c"}, out.Output["labels"])

	// a label in both lists stays; github: prefix and number targets
	out, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.labels", map[string]any{
		"issue": fmt.Sprintf("github:org/api#%d", n), "remove": []any{"stage:c", "bug", "missing"}, "add": "stage:c"}))
	require.NoError(t, err)
	require.Equal(t, []any{"stage:c"}, out.Output["labels"])
	out, err = typ.Execute(ctx, intCtx(t, "", ws), spec("github.labels", map[string]any{"issue": float64(n), "add": []any{}}))
	require.NoError(t, err)
	require.Equal(t, []any{"stage:c"}, out.Output["labels"])

	for name, a := range map[string]map[string]any{
		"unknown target": {"pr": "org/api#99", "add": "x"},
		"no repo":        {"pr": 1, "add": "x"},
		"bad type":       {"pr": n, "add": map[string]any{"a": 1}},
	} {
		_, err = typ.Execute(ctx, intCtx(t, "", nil), spec("github.labels", a))
		require.Error(t, err, name)
	}
}

func TestGitHubLabelsValidate(t *testing.T) {
	typ := nodes.NewGitHubLabels(ghdef("github.labels"), nil)
	ok := []map[string]any{
		{"pr": "#1", "add": "a"},
		{"issue": 1, "remove": []any{"a*", "b"}},
	}
	for _, a := range ok {
		require.Empty(t, typ.Validate(spec("github.labels", a), vc(t)), a)
	}
	bad := map[string]map[string]any{
		"neither target": {"add": "a"},
		"both targets":   {"pr": 1, "issue": 1, "add": "a"},
		"no add/remove":  {"pr": 1},
		"star not last":  {"pr": 1, "remove": []any{"a*b"}},
		"star first":     {"pr": 1, "remove": "*a"},
		"bad add type":   {"pr": 1, "add": 3},
	}
	for name, a := range bad {
		require.NotEmpty(t, typ.Validate(spec("github.labels", a), vc(t)), name)
	}
	s := spec("github.labels", map[string]any{"pr": 1, "add": "a"})
	s.Workspace = map[string]any{"repo": "org/api"}
	require.NotEmpty(t, typ.Validate(s, vc(t)))
}
