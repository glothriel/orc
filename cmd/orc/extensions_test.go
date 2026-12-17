package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/expr"
	ghfake "orc/internal/integrations/github/fake"
	"orc/internal/sys"
)

const nodeExt = `
export const nodes = {
  issue: {
    params: { type: "object", additionalProperties: false, properties: {} },
    ports: ["found"],
    async run(cfg, params, { fetch }) {
      const r = await fetch("github", "/repos/o/r/issues/1");
      return { port: "found", output: { title: r.json().title } };
    },
  },
};`

const pollExt = `
export const eventTypes = { seen: { summary: "Seen." } };
export const poll = { interval: "30s", async run(cfg, cursor, { fetch }) {
  const r = await fetch("github", "/repos/o/r/issues/1");
  return { entities: [{ kind: "issue", id: String(r.json().number), data: {} }] };
} };
export function diff(prev, cur) { return [{ type: "seen", subject: "github:o/r#1", data: {} }]; }`

const hookExt = `
export function hook(cfg, { headers, body, webhookSecret }) { return { status: 401 }; }`

func extConfig(t *testing.T, scripts map[string]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("plugins:\n  github:\n    token: env:GH_TOKEN\n    repos: [o/r]\n    scripts:\n")
	for k, src := range scripts {
		b.WriteString("      " + k + ": |\n")
		for _, l := range strings.Split(src, "\n") {
			b.WriteString("        " + l + "\n")
		}
	}
	return b.String()
}

func TestExtensionsConfigErrors(t *testing.T) {
	cases := map[string]struct{ cfg, want string }{
		"no script client": {"plugins:\n  slack:\n    bot_token: env:A\n    signing_secret: env:B\n    scripts:\n      a: export const nodes = {};\n", `plugin "slack"`},
		"non-bare key":     {extConfig(t, map[string]string{"Bad_Key": nodeExt}), "plugins.github.scripts.Bad_Key"},
		"syntax":           {extConfig(t, map[string]string{"one": "export const = ;"}), "plugins.github.scripts.one"},
		"unknown export":   {extConfig(t, map[string]string{"one": "export const proxies = {};"}), "plugins.github.scripts.one"},
		"not a string":     {"plugins:\n  github:\n    token: env:A\n    scripts:\n      one: {a: 1}\n", "plugins.github.scripts.one"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeScriptConfig(t, nil, c.cfg)
			_, err := loadCPConfig(path)
			require.ErrorContains(t, err, c.want)
		})
	}
}

func TestExtensionsValidate(t *testing.T) {
	cfg := writeScriptConfig(t, nil, extConfig(t, map[string]string{"one": nodeExt, "two": pollExt}))
	wf := filepath.Join(filepath.Dir(cfg), "workflows")
	require.NoError(t, os.WriteFile(filepath.Join(wf, "w.yaml"), []byte(`version: 1
name: w
trigger: { on: github.seen }
nodes:
  look: { type: github.issue, on: { found: done } }
  done: { type: end }
`), 0o600))
	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "validate", "--config", cfg, wf}, &out, &errOut), errOut.String())

	// without the config the extension types are unknown
	out.Reset()
	errOut.Reset()
	require.NotEqual(t, 0, run([]string{"orc", "validate", wf}, &out, &errOut))

	// a broken extension fails the validation
	bad := writeScriptConfig(t, nil, extConfig(t, map[string]string{"one": "export const nodes = 1;"}))
	out.Reset()
	errOut.Reset()
	require.NotEqual(t, 0, run([]string{"orc", "validate", "--config", bad, wf}, &out, &errOut))
	require.Contains(t, errOut.String(), "plugins.github.scripts.one")
}

func TestExtensionsEndToEnd(t *testing.T) {
	clock := sys.NewClock()
	gh := ghfake.New(clock, "bot", "gh-tok")
	defer gh.Close()
	gh.AddIssue("o/r", "Fix it", "body")
	t.Setenv("GH_TOKEN", "gh-tok")

	cfg := cpConfig{Plugins: map[string]any{"github": map[string]any{
		"token": "env:GH_TOKEN", "api_url": gh.Server().URL, "repos": []any{"o/r"},
		"scripts": map[string]any{"one": nodeExt, "two": pollExt, "three": hookExt},
	}}}
	ints, err := newIntegrations(cfg, clock, nil)
	require.NoError(t, err)
	ctx := context.Background()

	t.Run("node", func(t *testing.T) {
		nt, ok := ints.pluginTypes["github.issue"]
		require.True(t, ok)
		x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: stepRecorder{}, Eval: expr.New(0)}
		out, err := nt.Execute(ctx, x, core.NodeSpec{ID: "n", Type: "github.issue", Attrs: map[string]any{}})
		require.NoError(t, err)
		require.Equal(t, "found", out.Port)
		require.Equal(t, "Fix it", out.Output["title"])
	})

	t.Run("poll", func(t *testing.T) {
		src, ok := ints.sources.Get("github.two")
		require.True(t, ok)
		refs, _, err := src.Changed(ctx, core.PollCursor{Name: "poll:github.two"})
		require.NoError(t, err)
		require.Len(t, refs, 1)
		require.Contains(t, ints.polls, "github.two")
		_, ok = ints.differs.Get("github.two")
		require.True(t, ok)
	})

	t.Run("hook answers 401 without webhook_secret", func(t *testing.T) {
		h, ok := ints.hooks.Get("github.three")
		require.True(t, ok)
		r := httptest.NewRequest(http.MethodPost, "/hooks/github.three", strings.NewReader("{}"))
		require.Equal(t, http.StatusUnauthorized, h.ServeHook(httptest.NewRecorder(), r, "").Status)
	})
}
