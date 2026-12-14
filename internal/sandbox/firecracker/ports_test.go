package firecracker

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestAssignPortsSkipsFixed(t *testing.T) {
	spec := core.SandboxSpec{Gateways: []string{"a", "b", "c", "orc"}, Ports: map[string]int{"b": firstGatewayPort}}
	require.Equal(t, map[string]uint32{"a": firstGatewayPort + 1, "b": firstGatewayPort, "c": firstGatewayPort + 2, "orc": firstGatewayPort + 3}, assignPorts(spec))

	spec.Ports = nil
	require.Equal(t, map[string]uint32{"a": firstGatewayPort, "b": firstGatewayPort + 1, "c": firstGatewayPort + 2, "orc": firstGatewayPort + 3}, assignPorts(spec))
}
