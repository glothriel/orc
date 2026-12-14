package core_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

type nested struct {
	URL string `yaml:"url" doc:"The URL."`
}

type sample struct {
	Name    string            `yaml:"name" doc:"The name. Required."`
	Wait    time.Duration     `yaml:"wait" doc:"How long. Default 1m."`
	Skip    string            `yaml:"-"`
	Ptr     *nested           `yaml:"ptr" doc:"A pointer."`
	List    []nested          `yaml:"list" doc:"A list."`
	Map     map[string]nested `yaml:"map" doc:"A map."`
	Tags    []string          `yaml:"tags" doc:"Tags."`
	Env     map[string]string `yaml:"env" doc:"Env."`
	Any     map[string]any    `yaml:"any" doc:"Free."`
	Ref     string            `yaml:"token" doc:"A ref, env:NAME."`
	Plain   int               `doc:"No yaml tag."`
	Inlined nested            `yaml:",inline"`
}

func TestKeysOf(t *testing.T) {
	keys, err := core.KeysOf(&sample{})
	require.NoError(t, err)
	got := map[string]string{}
	var paths []string
	for _, k := range keys {
		got[k.Path] = k.Type
		paths = append(paths, k.Path)
	}
	require.Equal(t, []string{"name", "wait", "ptr", "ptr.url", "list", "list[].url", "map", "map.<name>.url",
		"tags", "env", "any", "token", "plain", "url"}, paths)
	require.Equal(t, "duration", got["wait"])
	require.Equal(t, "list of string", got["tags"])
	require.Equal(t, "mapping", got["any"])
	require.Equal(t, "integer", got["plain"])
	require.Equal(t, "The name. Required.", keys[0].Doc)
}

func TestKeysOfRequiresDoc(t *testing.T) {
	_, err := core.KeysOf(struct {
		A string `yaml:"a"`
	}{})
	require.ErrorContains(t, err, "no doc tag")
	_, err = core.KeysOf(struct {
		A struct {
			B string `yaml:"b"`
		} `yaml:"a" doc:"x"`
	}{})
	require.ErrorContains(t, err, "a.b")
	_, err = core.KeysOf(3)
	require.Error(t, err)
}

func TestDefinitionsJSON(t *testing.T) {
	d := core.Definitions{
		Nodes: []core.NodeDef{{Type: "x.y", Keys: []core.Key{{Name: "a", Kind: core.KindDuration, Required: true}},
			Ports: []core.Port{{Name: "ok"}, {Name: "fail", When: "on error"}}, Prose: func() string { return "p" }}},
		Configs: []core.ConfigDef{{File: "orc.yaml", Struct: sample{}}},
	}
	b, err := json.Marshal(d)
	require.NoError(t, err)
	require.Contains(t, string(b), `"kind":"duration"`)
	require.NotContains(t, string(b), "Struct")
	var back core.Definitions
	require.NoError(t, json.Unmarshal(b, &back))
	require.Equal(t, core.KindDuration, back.Nodes[0].Keys[0].Kind)
	require.Equal(t, []string{"ok", "fail"}, d.Nodes[0].PortNames())
	require.True(t, core.Definitions{}.Empty())
	require.False(t, d.Empty())
}
