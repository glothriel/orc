package webhook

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
	require.Equal(t, []string{"endpoints", "max_body", "cors_origins", "secrets"}, paths)
}

func TestDefinitionsNamePlugin(t *testing.T) {
	defs := definitions()
	require.NotNil(t, defs.Prose)
	require.NotEmpty(t, defs.Prose())
	require.Len(t, defs.Events, 1)
	require.Equal(t, EventReceived, defs.Events[0].Type)
	require.NotEmpty(t, defs.Events[0].Prose())
}
