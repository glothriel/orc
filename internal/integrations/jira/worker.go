package jira

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"orc/internal/core"
	"orc/internal/plugin"
)

var _ plugin.WorkerPlugin = jiraPlugin{}

// ReadCapability is the name of the capability with the read tools.
const ReadCapability = "jira.read"

// WorkerConfig is the plugins.jira section of worker.yaml: it has no keys, the
// node only turns the capabilities on.
type WorkerConfig struct{}

// Capabilities are the worker capabilities of the plugin: jira.read and jira.write. Every
// request goes through the tunnel to the proxy jira.
func (jiraPlugin) Capabilities(tunnel core.EgressTunnel, dec plugin.Decoder) (plugin.WorkerContribution, error) {
	var c WorkerConfig
	if err := dec.Decode(&c); err != nil {
		return plugin.WorkerContribution{}, err
	}
	client := newTunnelClient(tunnel)
	return plugin.WorkerContribution{
		Capabilities: []core.Capability{readCapability{client: client}, writeCapability{client: client}},
		Proxies:      []string{ProxyName},
	}, nil
}

// tunnelBase is a placeholder: the tunnel carries only the path and query,
// the control plane decides the host.
const tunnelBase = "http://jira.invalid"

// newTunnelClient returns a Client that holds no credentials and sends
// every request through the tunnel to the proxy jira.
func newTunnelClient(tunnel core.EgressTunnel) *Client {
	creds := func(context.Context) (string, string, error) { return "", "", nil }
	return NewClientFunc(tunnelBase, creds, &http.Client{Transport: tunnelTransport{tunnel: tunnel}})
}

// tunnelTransport is a RoundTripper over EgressTunnel.RoundTrip.
type tunnelTransport struct {
	tunnel core.EgressTunnel
}

func (t tunnelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.tunnel == nil {
		return nil, errors.New("jira: no egress tunnel")
	}
	out := req.Clone(req.Context())
	// The egress sets the credentials itself; none travel through it.
	out.Header.Del("Authorization")
	out.URL = &url.URL{Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery}
	out.Host = ""
	out.RequestURI = ""
	return t.tunnel.RoundTrip(req.Context(), ProxyName, core.SandboxAccess{}, out)
}
