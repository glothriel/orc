package oci

import (
	"testing"

	"orc/internal/plugin"
)

func TestPluginContract(t *testing.T) {
	plugin.TestPlugin(t, Plugin(), plugin.Contribution{})
}
