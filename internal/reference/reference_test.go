package reference

import (
	"encoding/json"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

type cfgFixture struct {
	Name  string `yaml:"name" doc:"the name"`
	Inner struct {
		Port int `yaml:"port" doc:"the port"`
	} `yaml:"inner" doc:"inner"`
}

func fixtureDump(t *testing.T) Dump {
	t.Helper()
	d, err := entryOf("acme", core.Definitions{
		Prose: func() string { return "Plugin prose." },
		Nodes: []core.NodeDef{{
			Type: "acme.say", Summary: "Says it.", Where: "control plane",
			Keys:    []core.Key{{Name: "text", Kind: core.KindString, Required: true, Templated: true, Meaning: "what | to say"}},
			Ports:   []core.Port{{Name: "done"}, {Name: "failed", When: "on error"}},
			Outputs: []core.Field{{Name: "id", Type: "string"}},
			Prose:   func() string { return "Node prose.\n" },
		}},
		Events:       []core.EventDef{{Type: "acme.said", Summary: "It was said.", Data: []core.Field{{Name: "text", Type: "string"}}}},
		Capabilities: []core.CapabilityDef{{Name: "acme.read", Summary: "Reads.", Params: []core.Key{{Name: "repo", Kind: core.KindString}}}},
		Configs:      []core.ConfigDef{{File: "orc.yaml", Path: "plugins.acme", Summary: "Config.", Struct: cfgFixture{}}},
		Proxies:      []core.ProxyDef{{Name: "acme", Summary: "Proxy."}},
		Functions:    []core.FunctionDef{{Name: "acme.token", Summary: "Token.", Args: []core.Field{{Name: "repo", Type: "string"}}, Returns: "string", ForScriptPlugins: true}, {Name: "acme.local", Summary: "Local."}},
		Stores:       []core.StoreDef{{Name: "acme", Summary: "Store."}},
	})
	require.NoError(t, err)
	return Dump{Version: Version, Entries: []Entry{{Name: CoreName, NodesProse: "Nodes intro.", EventsProse: "Events intro.", Prose: "Core prose.", Stores: []Store{{StoreDef: core.StoreDef{Name: "env", Summary: "Built in."}}}}, d}}
}

func paths(files []File) map[string]string {
	m := map[string]string{}
	for _, f := range files {
		m[f.Path] = f.Content
	}
	return m
}

func TestRender(t *testing.T) {
	files, err := Render(fixtureDump(t))
	require.NoError(t, err)
	m := paths(files)
	for _, p := range []string{
		"reference/nodes/acme.say.md", "reference/nodes/README.md",
		"reference/events/acme.said.md", "reference/events/README.md",
		"reference/capabilities/acme.read.md", "reference/config/orc.plugins.acme.md",
		"reference/plugins/acme.md", "reference/plugins/README.md",
	} {
		require.Contains(t, m, p)
	}
	node := m["reference/nodes/acme.say.md"]
	require.Contains(t, node, "# `acme.say`\n\nSays it.\n")
	require.Contains(t, node, "what \\| to say")
	require.Contains(t, node, "| `failed` | on error |")
	require.Contains(t, node, "Node prose.\n")
	// summary, tables, then prose
	require.Less(t, indexOf(node, "## Keys"), indexOf(node, "Node prose."))
	require.Contains(t, m["reference/config/orc.plugins.acme.md"], "`inner.port`")
	require.Contains(t, m["reference/events/README.md"], "## acme")
	require.Contains(t, m["reference/plugins/acme.md"], "Plugin prose.")
	acme := m["reference/plugins/acme.md"]
	require.Contains(t, acme, "### `acme.token`")
	require.Contains(t, acme, "| `repo` | string |  |")
	require.Contains(t, acme, "Returns: string.")
	require.Contains(t, acme, "script plugins that declare it in `uses`")
	require.Contains(t, acme, "### `acme.local`\n\nLocal.\n\nArguments: none.\n\nAvailable in: `proxies:` scripts in orc.yaml only.\n")
	require.Contains(t, m["reference/nodes/README.md"], "Nodes intro.")
	require.Contains(t, m["reference/events/README.md"], "Events intro.")
	require.NotContains(t, m, "reference/plugins/core.md")
	coreMd := m["reference/core.md"]
	require.Contains(t, coreMd, "# The core\n")
	require.Contains(t, coreMd, "| `env` | Built in. |")
	require.Contains(t, coreMd, "Core prose.")
}

func indexOf(s, sub string) int {
	for i := range s {
		if len(s)-i >= len(sub) && s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestRenderDeterministicAfterJSONRoundTrip(t *testing.T) {
	d := fixtureDump(t)
	a, err := Render(d)
	require.NoError(t, err)
	b, err := json.Marshal(d)
	require.NoError(t, err)
	var back Dump
	require.NoError(t, json.Unmarshal(b, &back))
	c, err := Render(back)
	require.NoError(t, err)
	require.Equal(t, a, c)
}

func TestRenderRejectsVersion(t *testing.T) {
	_, err := Render(Dump{Version: 99})
	require.Error(t, err)
}

func TestRenderDuplicatePage(t *testing.T) {
	d := fixtureDump(t)
	d.Entries[0].Nodes = []Node{d.Entries[1].Nodes[0]}
	_, err := Render(d)
	require.ErrorContains(t, err, "acme.say.md is defined by")
}

func TestBuildCoreFirstPluginsSorted(t *testing.T) {
	d, err := Build(core.Definitions{}, nil)
	require.NoError(t, err)
	require.Equal(t, Version, d.Version)
	require.Equal(t, CoreName, d.Entries[0].Name)
}

func TestBuildFailsForUndocumentedConfig(t *testing.T) {
	_, err := entryOf("x", core.Definitions{Configs: []core.ConfigDef{{File: "a.yaml", Struct: struct {
		A string `yaml:"a"`
	}{}}}})
	require.ErrorContains(t, err, "no doc tag")
}

func docsFS() fstest.MapFS {
	return fstest.MapFS{
		"quickstart.md":         {Data: []byte("# Quick\n")},
		"agents.md":             {Data: []byte("# Agents\n")},
		"setup/dev.md":          {Data: []byte("# Dev\n")},
		"migrations/v0.9.0.md":  {Data: []byte("# Nine\n")},
		"migrations/v0.10.0.md": {Data: []byte("# Ten\n")},
		"plans/x.md":            {Data: []byte("# Plan\n")},
		"reference/old.md":      {Data: []byte("# Old\n")},
	}
}

func TestNavigation(t *testing.T) {
	_, err := Navigation(nil, docsFS())
	require.Error(t, err) // listed pages are missing
	require.ErrorContains(t, err, "workflows.md is listed but cannot be read")

	fsys := docsFS()
	for _, s := range handwritten() {
		for _, it := range s.items {
			if _, ok := fsys[it.path]; !ok {
				fsys[it.path] = &fstest.MapFile{Data: []byte("# T " + it.path + "\n")}
			}
		}
	}
	files, err := Render(fixtureDump(t))
	require.NoError(t, err)
	nav, err := Navigation(files, fsys)
	require.NoError(t, err)
	require.Contains(t, nav, "- [Nine](migrations/v0.9.0.md)\n- [Ten](migrations/v0.10.0.md)")
	require.Contains(t, nav, "- [Node types](reference/nodes/README.md)\n  - [`acme.say`](reference/nodes/acme.say.md)")
	require.NotContains(t, nav, "plans/x.md")
	require.NotContains(t, nav, "reference/old.md")

	fsys["stray.md"] = &fstest.MapFile{Data: []byte("# Stray\n")}
	_, err = Navigation(files, fsys)
	require.ErrorContains(t, err, "stray.md is not listed")
}
