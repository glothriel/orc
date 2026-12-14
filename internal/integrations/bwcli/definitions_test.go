package bwcli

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
	require.Equal(t, []string{"password_file", "client_id", "client_secret", "server", "binary", "cache_ttl"}, paths)
}

func TestDefinitionsNamePlugin(t *testing.T) {
	defs := definitions()
	require.NotNil(t, defs.Prose)
	require.NotEmpty(t, defs.Prose())
	require.Equal(t, Name, defs.Stores[0].Name)
}
