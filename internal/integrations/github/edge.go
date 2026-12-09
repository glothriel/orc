package github

import (
	"orc/internal/core"
	"orc/internal/edge/capabilities"
	"orc/internal/plugin"
)

var _ plugin.EdgePlugin = githubPlugin{}

// Capabilities are the edge capabilities of the plugin: github.ci-logs,
// offered with plugins.github in edge.yaml. It reads through the proxy
// github-actions of the plugin on the control plane.
func (githubPlugin) Capabilities(tunnel core.EgressTunnel, dec plugin.Decoder) (plugin.EdgeContribution, error) {
	var c struct{}
	if err := dec.Decode(&c); err != nil {
		return plugin.EdgeContribution{}, err
	}
	return plugin.EdgeContribution{
		Capabilities: []core.Capability{capabilities.CILogs{Tunnel: tunnel, Proxy: ActionsProxy}},
		Proxies:      []string{ActionsProxy},
	}, nil
}
