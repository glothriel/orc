package expr_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/expr"
)

func env() core.EvalEnv {
	return core.EvalEnv{
		Lib: []string{`function double(x) { return x * 2 }`},
		Scope: map[string]any{
			"input": map[string]any{"issue": "ABC-1"},
			"vars":  map[string]any{"plan": map[string]any{"tasks": []any{map[string]any{"id": "a", "repo": "org/api"}, map[string]any{"id": "b", "repo": "org/api"}, map[string]any{"id": "c", "repo": "org/web"}}}},
			"nodes": map[string]any{"final-prs": map[string]any{"results": map[string]any{"x": map[string]any{"pr": 1.0}, "y": map[string]any{"pr": 2.0}}}},
		},
	}
}

func TestRender(t *testing.T) {
	ev := expr.New(0)
	ctx := context.Background()
	tests := []struct {
		name string
		tmpl any
		want any
	}{
		{"plain string", "hello", "hello"},
		{"non string", 3, 3},
		{"typed list", "{{vars.plan.tasks.map(t => t.id)}}", []any{"a", "b", "c"}},
		{"typed number", "{{ 1 + 2 }}", 3.0},
		{"typed object", "{{ ({a: 1}) }}", map[string]any{"a": 1.0}},
		{"typed undefined", "{{ vars.missing }}", nil},
		{"interpolate", "bot/{{input.issue}}-{{1+1}}", "bot/ABC-1-2"},
		{"interpolate object as json", "x={{ ({a: [1]}) }}", `x={"a":[1]}`},
		{"interpolate undefined", "x={{ vars.missing }}", "x=undefined"},
		{"builtin unique", "{{unique(vars.plan.tasks.map(t => t.repo))}}", []any{"org/api", "org/web"}},
		{"builtin values keys", "{{values(nodes['final-prs'].results).map(r => r.pr).concat(keys(nodes['final-prs'].results))}}", []any{1.0, 2.0, "x", "y"}},
		{"lib", "{{double(21)}}", 42.0},
		{"map recursive", map[string]any{"a": "{{input.issue}}", "b": []any{"{{1}}", "x"}, "c": 1}, map[string]any{"a": "ABC-1", "b": []any{1.0, "x"}, "c": 1}},
		{"list without templates", []any{"a"}, []any{"a"}},
		{"comment in expression", "{{ 1 // one\n }}", 1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ev.Render(ctx, env(), tt.tmpl)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRenderErrors(t *testing.T) {
	ev := expr.New(0)
	ctx := context.Background()
	tests := []struct {
		name    string
		tmpl    any
		wantErr string
	}{
		{"date now", "{{Date.now()}}", "Date.now is not allowed"},
		{"math random", "{{Math.random()}}", "Math.random is not allowed"},
		{"eval", "{{eval('1')}}", "eval is not allowed"},
		{"syntax", "{{ 1 + }}", "compile"},
		{"syntax in interpolation", "a {{ 1 + }}", "SyntaxError"},
		{"reference error", "{{ nope.x }}", "ReferenceError"},
		{"unclosed", "{{ 1", "unclosed"},
		{"empty", "{{ }}", "empty expression"},
		{"in map", map[string]any{"k": "{{ nope }}"}, "k:"},
		{"in list", []any{"{{ nope }}"}, "ReferenceError"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ev.Render(ctx, env(), tt.tmpl)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestScript(t *testing.T) {
	ev := expr.New(0)
	ctx := context.Background()
	got, err := ev.Script(ctx, env(), `
		const ids = vars.plan.tasks.map(t => t.id)
		return { port: ids.length > 2 ? "many" : "few", vars: { ids }, output: double(2) }`)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"port": "many", "vars": map[string]any{"ids": []any{"a", "b", "c"}}, "output": 4.0}, got)

	got, err = ev.Script(ctx, env(), `return undefined`)
	require.NoError(t, err)
	require.Nil(t, got)

	_, err = ev.Script(ctx, env(), `throw new Error("bad plan")`)
	require.ErrorContains(t, err, "bad plan")
}

func TestTimeout(t *testing.T) {
	ev := expr.New(20 * time.Millisecond)
	_, err := ev.Script(context.Background(), core.EvalEnv{}, `while (true) {}`)
	require.ErrorContains(t, err, "interrupted")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = expr.New(time.Hour).Render(ctx, core.EvalEnv{}, `{{ (function(){ while (true) {} })() }}`)
	require.ErrorContains(t, err, "interrupted")
}

func TestEnvErrors(t *testing.T) {
	ev := expr.New(0)
	ctx := context.Background()
	tests := []struct {
		name    string
		env     core.EvalEnv
		wantErr string
	}{
		{"lib syntax", core.EvalEnv{Lib: []string{"function ("}}, "lib 0"},
		{"lib throws", core.EvalEnv{Lib: []string{"throw new Error('x')"}}, "lib 0"},
		{"bad scope name", core.EvalEnv{Scope: map[string]any{"a-b": 1}}, "not an identifier"},
		{"unencodable scope", core.EvalEnv{Scope: map[string]any{"a": func() {}}}, "encode scope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ev.Render(ctx, tt.env, "{{1}}")
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
	// cached library is reused
	for range 2 {
		got, err := ev.Render(ctx, env(), "{{double(1)}}")
		require.NoError(t, err)
		require.InDelta(t, 2.0, got, 0)
	}
}

func TestAnalyzer(t *testing.T) {
	ev := expr.New(0)
	tests := []struct {
		name     string
		src      string
		script   bool
		wantRefs []string
		wantErr  string
	}{
		{"dot", "{{nodes.plan.result}}", false, []string{"plan"}, ""},
		{"brackets", `a {{nodes["check-plan"].output}} b {{ nodes['x'].y }}`, false, []string{"check-plan", "x"}, ""},
		{"not nodes", "{{vars.nodes.x}} {{ mynodes.y }}", false, []string{}, ""},
		{"dash breaks dot access", "{{nodes.check-plan.output}}", false, []string{"check"}, ""},
		{"syntax", "{{ 1 + }}", false, nil, "compile"},
		{"unclosed", "{{ 1", false, nil, "unclosed"},
		{"script", "return { port: nodes.a.x ? 'ok' : 'no' }", true, []string{"a"}, ""},
		{"script syntax", "return {", true, nil, "compile script"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var info core.ExprInfo
			var err error
			if tt.script {
				info, err = ev.CheckScript(tt.src)
			} else {
				info, err = ev.CheckTemplate(tt.src)
			}
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantRefs, info.NodeRefs)
		})
	}
	require.NoError(t, ev.CheckLibrary("function f() { return 1 }"))
	require.Error(t, ev.CheckLibrary("function ("))
}
