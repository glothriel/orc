package github

import (
	"orc/internal/core"
	"orc/internal/edge/capabilities"
	"orc/internal/plugin"
)

var _ plugin.EdgePlugin = githubPlugin{}

// EdgeConfig is the plugins.github section of edge.yaml.
type EdgeConfig struct {
	// CILogsProxy names the CP's proxy github.ci-logs reads the GitHub API
	// through. Empty: the capability is not offered.
	CILogsProxy string `yaml:"ci_logs_proxy"`
}

// Capabilities are the edge capabilities of the plugin: github.ci-logs,
// offered only with plugins.github.ci_logs_proxy.
func (githubPlugin) Capabilities(tunnel core.EgressTunnel, dec plugin.Decoder) (plugin.EdgeContribution, error) {
	var c EdgeConfig
	if err := dec.Decode(&c); err != nil {
		return plugin.EdgeContribution{}, err
	}
	if c.CILogsProxy == "" {
		return plugin.EdgeContribution{}, nil
	}
	return plugin.EdgeContribution{
		Capabilities: []core.Capability{capabilities.CILogs{Tunnel: tunnel, Proxy: c.CILogsProxy}},
		Proxies:      []string{c.CILogsProxy},
	}, nil
}
