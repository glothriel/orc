//go:build !op

package op

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/plugin"
	"orc/internal/secret"
)

type nodeDecoder struct{}

func (nodeDecoder) Decode(any) error { return nil }

func TestStubRejectsWithBuildTag(t *testing.T) {
	plugin.TestPlugin(t, Plugin())
	require.Contains(t, Plugin().Offline(nil).NotBuilt, "-tags op")
	_, err := Plugin().Build(plugin.PluginDeps{}, nodeDecoder{})
	require.ErrorContains(t, err, "-tags op")
	err = Plugin().Check(nodeDecoder{}, secret.NewChecker(nil, nil))
	require.ErrorContains(t, err, "-tags op")
}
