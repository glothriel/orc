package github

import (
	"orc/internal/core"
	"orc/internal/plugin"
)

var _ plugin.WorkerPlugin = githubPlugin{}

// Capabilities are the worker capabilities of the plugin: github.workflow-run-logs,
// offered with plugins.github in worker.yaml. It reads through the proxy
// github-actions of the plugin on the control plane.
func (githubPlugin) Capabilities(tunnel core.EgressTunnel, dec plugin.Decoder) (plugin.WorkerContribution, error) {
	var c struct{}
	if err := dec.Decode(&c); err != nil {
		return plugin.WorkerContribution{}, err
	}
	return plugin.WorkerContribution{
		Capabilities: []core.Capability{WorkflowRunLogs{Tunnel: tunnel, Proxy: ActionsProxy}},
		Proxies:      []string{ActionsProxy},
	}, nil
}
