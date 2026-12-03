package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/sandbox/host"
)

func TestSandboxDriverConfig(t *testing.T) {
	d, err := sandboxDriver(edgeConfig{Root: "/r"})
	require.NoError(t, err)
	require.Equal(t, host.Driver{Root: "/r/sandboxes"}, d)
	_, err = sandboxDriver(edgeConfig{Sandbox: sandboxConfig{Driver: "chroot"}})
	require.ErrorContains(t, err, `sandbox.driver: "chroot" is not host or firecracker`)
}
