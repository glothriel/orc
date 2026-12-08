package firecracker

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestAssignPortsSkipsFixed(t *testing.T) {
	spec := core.SandboxSpec{Services: []string{"a", "b", "c", "orc"}, Ports: map[string]int{"b": firstServicePort}}
	require.Equal(t, map[string]uint32{"a": firstServicePort + 1, "b": firstServicePort, "c": firstServicePort + 2, "orc": firstServicePort + 3}, assignPorts(spec))

	spec.Ports = nil
	require.Equal(t, map[string]uint32{"a": firstServicePort, "b": firstServicePort + 1, "c": firstServicePort + 2, "orc": firstServicePort + 3}, assignPorts(spec))
}
