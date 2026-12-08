package github

import (
	"orc/internal/core"
	"orc/internal/edge/capabilities"
	"orc/internal/plugin"
)

var _ plugin.EdgePlugin = githubPlugin{}

// Capabilities are the edge capabilities of the plugin: github.ci-logs.
func (githubPlugin) Capabilities(tunnel core.EgressTunnel) []core.Capability {
	return []core.Capability{capabilities.CILogs{Tunnel: tunnel}}
}
