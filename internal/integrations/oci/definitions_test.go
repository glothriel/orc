package oci

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestPluginConfigKeysAreDocumented(t *testing.T) {
	keys, err := core.KeysOf(PluginConfig{})
	require.NoError(t, err)
	var paths []string
	for _, k := range keys {
		paths = append(paths, k.Path)
	}
	require.Equal(t, []string{"registries", "poll_interval"}, paths)
}

func TestDefinitionsNamePlugin(t *testing.T) {
	defs := definitions()
	require.NotNil(t, defs.Prose)
	require.NotEmpty(t, defs.Prose())
	require.Equal(t, "oci.token", defs.Functions[0].Name)
}

func TestEventDefMatchesDiffer(t *testing.T) {
	defs := definitions()
	require.Len(t, defs.Events, 1)
	require.Equal(t, eventTypes(), []string{defs.Events[0].Type})
	require.NotEmpty(t, defs.Events[0].Prose())
	var got []string
	for _, f := range defs.Events[0].Data {
		got = append(got, f.Name)
	}
	d := NewDiffer()
	prev := snap(map[string]string{"v1": "sha256:a"})
	ev, err := d.Diff(&prev, snap(map[string]string{"v1": "sha256:b"}))
	require.NoError(t, err)
	require.Len(t, ev, 1)
	for k := range ev[0].Data {
		require.Contains(t, got, k)
	}
	require.Len(t, ev[0].Data, len(got))
}
