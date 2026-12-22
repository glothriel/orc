package scriptplugin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// mapDecoder is a plugin.Decoder over a value, as the config node.
type mapDecoder map[string]any

func (d mapDecoder) Decode(v any) error {
	m, ok := v.(*map[string]any)
	if !ok {
		return nil
	}
	*m = d
	return nil
}

func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, src := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte(src), 0o600))
	}
	return dir
}

func loadFixture(t *testing.T) plugin.Plugin {
	t.Helper()
	ps, err := Load("testdata/plugins")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	return ps[0]
}

func TestLoadPairsFilesAndIgnoresOthers(t *testing.T) {
	p := loadFixture(t).(*scriptPlugin)
	require.Equal(t, "loki", p.Name())
	require.NotNil(t, p.module)
	require.NotNil(t, p.workerModule)
	require.Len(t, p.tools, 1)
	require.Equal(t, "loki.logs", p.tools[0].full)
}

func TestLoadMissingDir(t *testing.T) {
	ps, err := Load(filepath.Join(t.TempDir(), "none"))
	require.NoError(t, err)
	require.Empty(t, ps)
}

func TestLoadWorkerOnly(t *testing.T) {
	dir := writeDir(t, map[string]string{"solo.worker.js": "export const configSchema = {type: 'object'};"})
	ps, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, ps, 1)
	err = ps[0].Check(mapDecoder{"a": 1}, secret.NewChecker(nil, nil))
	require.ErrorContains(t, err, "no control plane file")
}

func TestLoadErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"bad name":          {map[string]string{"Bad-Name.js": ""}, "Bad-Name"},
		"dotted name":       {map[string]string{"a.b.js": ""}, `"a.b"`},
		"unknown export":    {map[string]string{"x.js": "export const evnetTypes = {};"}, `unknown export "evnetTypes"`},
		"old tool export":   {map[string]string{"x.worker.js": "export const capabilities = {};"}, `unknown export "capabilities"`},
		"syntax":            {map[string]string{"x.js": "export const = ;"}, "x.js"},
		"bad schema":        {map[string]string{"x.js": "export const configSchema = {type: 'nope'};"}, "configSchema"},
		"schema not obj":    {map[string]string{"x.js": "export const configSchema = 3;"}, "configSchema"},
		"bad event data":    {map[string]string{"x.js": "export const eventTypes = {a: {data: {type: 'nope'}}};"}, "eventTypes.a.data"},
		"bad event name":    {map[string]string{"x.js": "export const eventTypes = {'a.b': {}};"}, `"a.b"`},
		"outside proxy":     {map[string]string{"x.js": "export const proxies = {'a.b': {}};"}, `"a.b"`},
		"bad node params":   {map[string]string{"x.js": "export const nodes = {q: {params: {type: 'nope'}, run() {}}};"}, "nodes.q.params"},
		"node no run":       {map[string]string{"x.js": "export const nodes = {q: {params: {type: 'object'}}};"}, "nodes.q.run"},
		"worker ref":        {map[string]string{"x.worker.js": "export const configSchema = {type:'object', properties:{k:{type:'string', format:'ref'}}};"}, "holds no secrets"},
		"worker cap ref":    {map[string]string{"x.worker.js": "export const tools = {c: {params: {type:'object', properties:{k:{type:'string', format:'ref'}}}, tools() {}}};"}, "holds no secrets"},
		"worker cap bad":    {map[string]string{"x.worker.js": "export const tools = {c: {params: {type:'nope'}, tools() {}}};"}, "tools.c.params"},
		"worker proxy":      {map[string]string{"x.worker.js": "export const tools = {c: {params: {type:'object'}, proxies: ['other'], tools() {}}};"}, `"x/"`},
		"worker proxy dash": {map[string]string{"x.worker.js": "export const tools = {c: {params: {type:'object'}, proxies: ['x-y'], tools() {}}};"}, `"x/"`},
		"worker setup":      {map[string]string{"x.worker.js": "export const pluginSetup = 1;"}, "x.worker.js: pluginSetup must be a function"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeDir(t, tc.files))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestOffline(t *testing.T) {
	c := loadFixture(t).Offline(nil)
	require.Equal(t, []string{"loki.alert"}, c.EventTypes)
	require.Equal(t, []string{"loki", "loki/push"}, c.ProxyNames)
	require.Len(t, c.UI, 1)
	require.Equal(t, "loki", c.UI[0].System)
	require.Equal(t, "loki.alert", c.Definitions.Events[0].Type)
	require.Equal(t, "The alert rule.", c.Definitions.Events[0].Data[0].Meaning)
	var paths []string
	for _, k := range c.Definitions.Configs[0].Keys {
		paths = append(paths, k.Path)
	}
	require.Equal(t, []string{"api_key", "labels", "labels.team", "max_lines", "url"}, paths)
	require.Equal(t, "ref", c.Definitions.Configs[0].Keys[0].Type)
	require.Contains(t, c.Definitions.Configs[0].Keys[0].Doc, "Required.")
	require.Contains(t, c.Definitions.Configs[0].Keys[3].Doc, "Default 300.")
}

func TestContract(t *testing.T) {
	plugin.TestPlugin(t, loadFixture(t))
}

func TestCheckDecodesStrictly(t *testing.T) {
	p := loadFixture(t)
	refs := secret.NewChecker(nil, nil)
	ok := mapDecoder{"url": "https://loki:3100", "api_key": "env:KEY"}
	require.NoError(t, p.Check(ok, refs))

	for name, tc := range map[string]struct {
		cfg  mapDecoder
		want string
	}{
		"unknown key":   {mapDecoder{"url": "https://l", "api_key": "env:K", "extra": 1}, "extra"},
		"missing":       {mapDecoder{"url": "https://l"}, "api_key"},
		"wrong type":    {mapDecoder{"url": "https://l", "api_key": "env:K", "max_lines": "many"}, "max_lines"},
		"bad format":    {mapDecoder{"url": "not a uri", "api_key": "env:K"}, "url"},
		"bad ref":       {mapDecoder{"url": "https://l", "api_key": "nostore:K"}, "api_key"},
		"literal value": {mapDecoder{"url": "https://l", "api_key": "plain-secret"}, "api_key"},
	} {
		t.Run(name, func(t *testing.T) {
			err := p.Check(tc.cfg, refs)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "plugins.loki")
		})
	}
}

func TestBuildFillsDefaults(t *testing.T) {
	p := loadFixture(t).(*scriptPlugin)
	cfg, err := p.decode(mapDecoder{"url": "https://l", "api_key": "env:K", "labels": map[string]any{}}, nil)
	require.NoError(t, err)
	require.EqualValues(t, 300, cfg["max_lines"])
	require.Equal(t, map[string]any{"team": "ops"}, cfg["labels"])

	_, err = p.Build(plugin.PluginDeps{}, mapDecoder{"url": "https://l"})
	require.Error(t, err)
}

func TestNoConfigSchemaAcceptsNoKeys(t *testing.T) {
	ps, err := Load(writeDir(t, map[string]string{"bare.js": "export const eventTypes = {};"}))
	require.NoError(t, err)
	refs := secret.NewChecker(nil, nil)
	require.NoError(t, ps[0].Check(mapDecoder{}, refs))
	require.Error(t, ps[0].Check(mapDecoder{"k": 1}, refs))
}

func TestPrefixMapping(t *testing.T) {
	got := func(s string, err error) string {
		require.NoError(t, err)
		return s
	}
	require.Equal(t, "p.alert", got(EventType("p", "alert")))
	require.Equal(t, "p.query", got(NodeType("p", "query")))
	require.Equal(t, "p.logs", got(Tool("p", "logs")))
	require.Equal(t, "p:svc", got(Subject("p", "svc")))
	require.Equal(t, "p", got(Proxy("p", "p")))
	require.Equal(t, "p/x", got(Proxy("p", "x")))
	_, err := Proxy("p", "a/b")
	require.Error(t, err)
	for _, bad := range []string{"", "a.b", "a:b", "../x", "A", "a b", "-a"} {
		_, err := EventType("p", bad)
		require.Error(t, err, bad)
		_, err = NodeType("p", bad)
		require.Error(t, err, bad)
		_, err = Proxy("p", bad)
		require.Error(t, err, bad)
	}
	_, err = Subject("p", "")
	require.Error(t, err)
}
