package dsl_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// writeDir creates a workflows directory from path -> content.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return dir
}

func TestLoadDirProblems(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "lib and schema problems",
			files: map[string]string{
				"a.yaml":            "version: 1\nname: a\nnodes:\n  done: { type: end }\n",
				"lib/bad.js":        "function (",
				"schemas/bad.json":  `{"type": 12}`,
				"schemas/json.json": `{`,
			},
			want: []string{
				"lib/bad.js:1: compile library: SyntaxError: Unexpected token (",
				"schemas/bad.json:1: schema schemas/bad.json: \"mem:///schemas/bad.json#\" is not valid against metaschema",
				"schemas/json.json:1: schema schemas/json.json: unexpected EOF",
			},
		},
		{
			name:  "projects.yaml is a workflow file",
			files: map[string]string{"projects.yaml": "ABC: [org/api]\n"},
			want: []string{`projects.yaml:1: unknown key "ABC"`, `projects.yaml:1: missing required key "version"`,
				`projects.yaml:1: missing required key "name"`, `projects.yaml:1: missing required key "nodes"`},
		},
		{
			name: "structure",
			files: map[string]string{
				"s.yaml": `version: "1"
name: 7
trigger: { match: [], x: 1 }
input: { type: 12 }
vars: []
budgets: { a: 3, b: { reset_on: x } }
defaults: []
workspace: { repo: [], repos: 3, other: 1 }
output: 1
nodes:
  done: { type: end, on: [], budget: [], set: 1 }
  x: 3
  y: { on: { a: 1 } }
`,
			},
			want: []string{
				"s.yaml:1: version must be 1",
				"s.yaml:2: name must be a string",
				"s.yaml:3: trigger.match must be a mapping",
				"s.yaml:3: unknown key \"x\" in trigger",
				"s.yaml:3: trigger.on or trigger.cron is required",
				"s.yaml:5: vars must be a mapping",
				"s.yaml:6: budget \"a\" must be a mapping {max, reset_on}",
				"s.yaml:6: budget \"b\": reset_on must be a list of node ids",
				"s.yaml:6: budget \"b\": max is required",
				"s.yaml:7: defaults must be a mapping",
				"s.yaml:8: workspace.repo must be a string",
				"s.yaml:8: workspace.repos must be a template or a list",
				"s.yaml:8: unknown key \"other\" in workspace",
				"s.yaml:9: output must be a mapping",
				"s.yaml:11: node \"done\": on must be a mapping",
				"s.yaml:11: node \"done\": budget must be a string",
				"s.yaml:11: node \"done\": set must be a mapping",
				"s.yaml:12: node \"x\" must be a mapping",
				"s.yaml:13: node \"y\": missing required key \"type\"",
				"s.yaml:13: node \"y\": on.a must be a string",
				"s.yaml:4: input: schema input: \"mem:///input#\" is not valid against metaschema",
			},
		},
		{
			name:  "not a mapping",
			files: map[string]string{"m.yaml": "- 1\n"},
			want:  []string{"m.yaml:1: workflow must be a mapping"},
		},
		{
			name:  "empty nodes and aliases",
			files: map[string]string{"e.yaml": "version: 1\nname: e\nnodes: {}\n", "f.yaml": "version: 1\nname: &n f\nother: *n\nnodes: {}\n"},
			want:  []string{"e.yaml:3: nodes must be a non-empty mapping", "f.yaml:3: yaml: aliases are not supported"},
		},
		{
			name:  "empty document",
			files: map[string]string{"g.yaml": "# nothing\n"},
			want:  []string{"g.yaml:1: yaml: expected exactly one non-empty document"},
		},
		{
			name: "defaults targets and trigger templates",
			files: map[string]string{"h.yaml": `version: 1
name: h
trigger: { on: x, match: { a: "{{nodes.zz.a}}" } }
defaults: { on: { failed: ghost } }
workspace: { repo: "{{nodes.yy.r}}" }
nodes:
  done: { type: end }
`},
			want: []string{
				"h.yaml:3: trigger.match.a: reference to unknown node \"zz\"",
				"h.yaml:4: defaults.on.failed: node \"ghost\" does not exist",
				"h.yaml:5: workspace.repo: reference to unknown node \"yy\"",
			},
		},
		{
			name: "trigger lock",
			files: map[string]string{
				"lk-cron.yaml": "version: 1\nname: lk-cron\ntrigger: { cron: \"0 9 * * *\", lock: x }\nnodes:\n  a: { type: end }\n",
				"lk-bad.yaml":  "version: 1\nname: lk-bad\ntrigger: { on: x, lock: \"{{event.\" }\nnodes:\n  a: { type: end }\n",
			},
			want: []string{
				"lk-cron.yaml:3: trigger.lock cannot be combined with trigger.cron",
				"lk-bad.yaml:3: trigger.lock:",
			},
		},
		{
			name: "sandbox image",
			files: map[string]string{
				"ok2.yaml":  "version: 1\nname: ok2\nsandbox: { image: big-1 }\nnodes:\n  a: { type: end }\n  b: 1\n",
				"bad.yaml":  "version: 1\nname: bad\nsandbox: { image: Big_1, size: 1 }\nnodes:\n  a: { type: end, sandbox: { image: x } }\n",
				"bad2.yaml": "version: 1\nname: bad2\nsandbox: 3\nnodes:\n  a: { type: agent, prompt: x, sandbox: big, on: { done: a, failed: a } }\n",
				"par.yaml":  "version: 1\nname: par\nnodes:\n  m: { type: map, items: \"{{[]}}\", key: \"{{item}}\", run: ok2, sandbox: parent, on: { done: n, failed: n, invalid: n } }\n  n: { type: map, items: \"{{[]}}\", key: \"{{item}}\", run: ok2, sandbox: own, on: { done: m, failed: m, invalid: m } }\n",
			},
			want: []string{
				"ok2.yaml:6: node \"b\" must be a mapping",
				"bad.yaml:3: sandbox.image \"Big_1\" is not an image name (lowercase letters, digits and -, at most 31 characters)",
				"bad.yaml:3: unknown key \"size\" in sandbox",
				"bad.yaml:5: node \"a\": type end does not accept sandbox",
				"bad2.yaml:3: sandbox must be a mapping",
				"bad2.yaml:5: node \"a\": unknown attribute \"sandbox\" for type agent",
				"par.yaml:4: node \"m\": run: workflow \"ok2\" sets sandbox.image, which a child with sandbox: parent cannot switch",
			},
		},
		{
			name: "interrupt problems",
			files: map[string]string{
				"i1.yaml": "version: 1\nname: i1\ninterrupt: { x: 1 }\nnodes:\n  done: { type: end }\n",
				"i2.yaml": "version: 1\nname: i2\ninterrupt: { event: [] }\nnodes:\n  done: { type: end }\n",
				"i3.yaml": "version: 1\nname: i3\ninterrupt: { event: x }\nnodes:\n  done: { type: end }\n",
				"i4.yaml": "version: 1\nname: i4\ninterrupt:\n  event:\n    - { type: a, other: 1 }\n    - { match: {} }\n    - { type: a }\n    - { type: b, match: [] }\n    - { type: c, match: { a: { b: \"{{input.x}}\" } } }\nnodes:\n  done: { type: end }\n",
			},
			want: []string{
				"i1.yaml:3: unknown key \"x\" in interrupt",
				"i1.yaml:3: interrupt.event is required",
				"i2.yaml:3: interrupt.event must be a non-empty list",
				"i3.yaml:3: interrupt.event must be a non-empty list",
				"i4.yaml:5: interrupt.event[0]: unknown key \"other\"",
				"i4.yaml:6: interrupt.event[1]: type is required",
				"i4.yaml:7: interrupt.event[2]: type a appears twice",
				"i4.yaml:8: interrupt.event[3]: match must be a mapping",
				"i4.yaml:9: interrupt.event[4]: match.a.b must be a literal",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeDir(t, tt.files)
			defs, probs, err := loader(t).LoadDir(dir)
			require.NoError(t, err)
			got := strs(probs)
			require.Len(t, got, len(tt.want), got)
			for _, w := range tt.want {
				found := false
				for _, g := range got {
					found = found || strings.HasPrefix(g, w)
				}
				require.True(t, found, "missing %q in %q", w, got)
			}
			if len(probs) > 0 {
				require.Empty(t, defs)
			}
		})
	}
}

func TestLoadTriggerLock(t *testing.T) {
	dir := writeDir(t, map[string]string{"lk.yaml": "version: 1\nname: lk\ntrigger: { on: x, lock: \"{{event.data.id}}\" }\nnodes:\n  a: { type: end }\n"})
	defs, probs, err := loader(t).LoadDir(dir)
	require.NoError(t, err)
	require.Empty(t, probs)
	require.Len(t, defs, 1)
	require.Equal(t, "{{event.data.id}}", defs[0].Trigger.Lock)
}

func TestLoadIOErrors(t *testing.T) {
	_, _, err := loader(t).LoadDir(filepath.Join(t.TempDir(), "missing"))
	require.Error(t, err)
	_, _, err = loader(t).LoadFile(filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)
	_, _, err = loader(t).LoadFile(filepath.Join(t.TempDir(), "missing", "x.yaml"))
	require.Error(t, err)
}

func TestHashDependsOnContent(t *testing.T) {
	a := writeDir(t, map[string]string{"a.yaml": "version: 1\nname: a\nnodes:\n  done: { type: end }\n", "prompts/p.md": "x"})
	b := writeDir(t, map[string]string{"a.yaml": "version: 1\nname: a\nnodes:\n  done: { type: end }\n", "prompts/p.md": "y"})
	da, probs, err := loader(t).LoadFile(filepath.Join(a, "a.yaml"))
	require.NoError(t, err)
	require.Empty(t, probs)
	db, _, err := loader(t).LoadFile(filepath.Join(b, "a.yaml"))
	require.NoError(t, err)
	da2, _, err := loader(t).LoadFile(filepath.Join(a, "a.yaml"))
	require.NoError(t, err)
	require.NotEqual(t, da.Hash, db.Hash)
	require.Equal(t, da.Hash, da2.Hash)
	require.Equal(t, "x", da.Files["prompts/p.md"])
}

func TestDefaultsAndBudgetsAreMerged(t *testing.T) {
	dir := writeDir(t, map[string]string{"m.yml": `version: 1
name: m
input: { $ref: schemas/in.json }
budgets: { b: { max: 2, reset_on: [first] } }
defaults: { on: { failed: bad, exhausted: bad } }
nodes:
  first:
    type: script
    budget: b
    code: "return { port: 'ok' }"
    on: { ok: done }
  done: { type: end }
  bad: { type: end, status: failed }
`, "schemas/in.json": `{"type": "object"}`})
	def, probs, err := loader(t).LoadFile(filepath.Join(dir, "m.yml"))
	require.NoError(t, err)
	require.Empty(t, strs(probs))
	require.Equal(t, map[string]string{"ok": "done", "failed": "bad", "exhausted": "bad"}, def.Nodes[0].On)
	require.Nil(t, def.Nodes[1].On)
	require.Equal(t, 2, def.Budgets["b"].Max)
	require.Equal(t, []string{"first"}, def.Budgets["b"].ResetOn)
}

func TestLabels(t *testing.T) {
	body := "version: 1\nname: m\n%snodes:\n  done: { type: end }\n"
	load := func(extra string) ([]string, []string) {
		dir := writeDir(t, map[string]string{"m.yaml": strings.Replace(body, "%s", extra, 1)})
		def, probs, err := loader(t).LoadFile(filepath.Join(dir, "m.yaml"))
		require.NoError(t, err)
		return def.Labels, strs(probs)
	}
	labels, probs := load("labels: [agent, resume]\n")
	require.Empty(t, probs)
	require.Equal(t, []string{"agent", "resume"}, labels)
	labels, probs = load("")
	require.Empty(t, probs)
	require.Empty(t, labels)
	_, probs = load("labels: agent\n")
	require.Equal(t, []string{"m.yaml:3: labels must be a list of strings"}, probs)
}

func TestInterruptLoads(t *testing.T) {
	dir := writeDir(t, map[string]string{
		"a.yaml": "version: 1\nname: a\ninterrupt: { event: [{ type: github.issue_closed, match: { author: humans } }, { type: github.pr_closed }] }\nnodes:\n  done: { type: end }\n",
		"b.yaml": "version: 1\nname: b\nnodes:\n  done: { type: end }\n",
	})
	a, probs, err := loader(t).LoadFile(filepath.Join(dir, "a.yaml"))
	require.NoError(t, err)
	require.Empty(t, probs)
	require.Equal(t, []core.EventFilter{
		{Type: "github.issue_closed", Match: map[string]any{"author": "humans"}},
		{Type: "github.pr_closed"},
	}, a.Interrupt)
	b, probs, err := loader(t).LoadFile(filepath.Join(dir, "b.yaml"))
	require.NoError(t, err)
	require.Empty(t, probs)
	require.Empty(t, b.Interrupt)
}

func TestTriggerCron(t *testing.T) {
	tests := []struct {
		name, trigger string
		want          string
	}{
		{"valid", `{ cron: "0 9 * * 1-5", timezone: Europe/Warsaw }`, ""},
		{"valid without timezone", `{ cron: "*/5 * * * *" }`, ""},
		{"with on", `{ on: github.issue_labeled, cron: "0 9 * * *" }`, "a.yaml:3: trigger.cron cannot be combined"},
		{"with match", `{ cron: "0 9 * * *", match: { a: 1 } }`, "a.yaml:3: trigger.cron cannot be combined"},
		{"neither", `{ timezone: UTC, x: 1 }`, "a.yaml:3: trigger.on or trigger.cron is required"},
		{"timezone alone", `{ on: x, timezone: UTC }`, "a.yaml:3: trigger.timezone needs trigger.cron"},
		{"unknown timezone", `{ cron: "0 9 * * *", timezone: Mars/Base }`, `a.yaml:3: trigger.timezone: unknown timezone "Mars/Base"`},
		{"six fields", `{ cron: "0 0 9 * * *" }`, "a.yaml:3: trigger.cron: \"0 0 9 * * *\" must have exactly 5 fields"},
		{"every descriptor", `{ cron: "@every 1s" }`, "a.yaml:3: trigger.cron: \"@every 1s\" must have exactly 5 fields"},
		{"daily descriptor", `{ cron: "@daily" }`, "a.yaml:3: trigger.cron: \"@daily\" must have exactly 5 fields"},
		{"invalid", `{ cron: "99 * * * *" }`, "a.yaml:3: trigger.cron: invalid expression"},
		{"CRON_TZ", `{ cron: "CRON_TZ=UTC 0 9 * * *" }`, "a.yaml:3: trigger.cron: use trigger.timezone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "version: 1\nname: a\ntrigger: " + tt.trigger + "\nnodes:\n  done: { type: end }\n"
			dir := writeDir(t, map[string]string{"a.yaml": src})
			def, probs, err := loader(t).LoadFile(filepath.Join(dir, "a.yaml"))
			require.NoError(t, err)
			var got []string
			for _, p := range probs {
				got = append(got, p.String())
			}
			if tt.want == "" {
				require.Empty(t, got)
				require.NotNil(t, def.Trigger)
				require.NotEmpty(t, def.Trigger.Cron)
				return
			}
			require.NotEmpty(t, got)
			require.Contains(t, strings.Join(got, "\n"), tt.want)
		})
	}
}

func TestEventTypesAreChecked(t *testing.T) {
	src := `version: 1
name: a
trigger: { on: pr.merged }
interrupt: { event: [{ type: github.issue_closed }, { type: issue.closed }] }
nodes:
  w:
    type: wait
    event: [{ type: github.pr_merged }, { type: pr.closed }]
    on: { github.pr_merged: done, pr.closed: done }
  done: { type: end }
`
	dir := writeDir(t, map[string]string{"a.yaml": src})
	known := []string{"github.pr_merged", "github.issue_closed"}

	_, probs, err := loader(t).WithEventTypes(known).LoadFile(filepath.Join(dir, "a.yaml"))
	require.NoError(t, err)
	var got []string
	for _, p := range probs {
		if strings.Contains(p.Message, "unknown event type") {
			got = append(got, p.String())
		}
	}
	require.Equal(t, []string{
		`a.yaml:3: trigger.on: unknown event type "pr.merged"`,
		`a.yaml:4: interrupt.event[1]: unknown event type "issue.closed"`,
		`a.yaml:8: node "w": event: unknown event type "pr.closed"`,
	}, got)

	_, probs, err = loader(t).LoadFile(filepath.Join(dir, "a.yaml"))
	require.NoError(t, err)
	for _, p := range probs {
		require.NotContains(t, p.Message, "unknown event type")
	}
}
