// Package plugin is the abstraction GitHub, Jira and Slack sit behind: a
// plugin is named, built from its own config node, and contributes sources,
// differs, event types, node types, subject linkers, script functions, proxies, a git host, edge
// capabilities and UI metadata only through Contribution. The Registry
// enforces that everything a plugin contributes carries the plugin's name.
package plugin

import (
	"context"
	"log/slog"
	"time"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/nodes"
	"orc/internal/secret"
)

// Plugin is one integration. Name is the plugin's name: its source and
// differ, node type prefix (<name>.), event type prefix (<name>.), script function prefix (<name>.), subject
// prefix (<name>:) and UI system all equal or start with it.
type Plugin interface {
	Name() string
	// Build creates the plugin from its config node and the shared deps.
	Build(deps PluginDeps, cfg Decoder) (Contribution, error)
	// Offline returns the node types and UI metadata only, with no clients,
	// for `orc validate` without a config. cfg is the plugin's config node,
	// nil without one; it lets proxy names that depend on the config be
	// known offline.
	Offline(cfg Decoder) Contribution
	// Check decodes and statically checks the config node, with no
	// environment and no clients, for `orc validate --config`. refs checks
	// the secret refs of the config.
	Check(cfg Decoder, refs *secret.Checker) error
}

// GitHostPlugin is implemented by plugins with a git host. GitFiles builds
// only the file reader of the git host from the config node, with no
// webhook, no labels and no other environment.
type GitHostPlugin interface {
	// GitProxy is the name of the plugin's proxy for the workspace's git;
	// the plugin's sandbox proxies must include it.
	GitProxy() string
	GitFiles(deps PluginDeps, cfg Decoder) (nodes.RepoFiles, error)
}

// SandboxProxy is the sandbox side of a proxy: the gateway the edge serves
// in a sandbox and the environment the sandbox gets for it.
type SandboxProxy struct {
	// Name equals the plugin's name or starts with "<name>-".
	Name string
	// Env returns the environment variables for the gateway's url and the
	// job's token.
	Env func(url, token string) (map[string]string, error)
	// Port is the fixed gateway port (0: any).
	Port int
	// NoToken serves the gateway without a token check.
	NoToken bool
}

// SandboxPlugin is implemented by plugins that provide the sandbox side of
// their proxies. SandboxProxies is called with the plugin's config node, or
// a nil Decoder when the plugin is not in edge.yaml; it then returns the
// config-free proxies.
type SandboxPlugin interface {
	SandboxProxies(cfg Decoder) ([]SandboxProxy, error)
}

// EgressPlugin is implemented by plugins that check the settings a job
// declares under sandbox.egress.<proxy>. CheckEgress rejects settings for a
// proxy the plugin does not provide.
type EgressPlugin interface {
	CheckEgress(cfg Decoder, proxy string, settings map[string]any) error
}

// EdgePlugin is implemented by plugins that add capabilities to the edge.
// Capabilities is called for a plugin configured under plugins: in
// edge.yaml, with that node; the tunnel is nil when only the config is
// checked.
type EdgePlugin interface {
	Capabilities(tunnel core.EgressTunnel, cfg Decoder) (EdgeContribution, error)
}

// EdgeContribution is what a plugin adds to the edge.
type EdgeContribution struct {
	Capabilities []core.Capability
	// Proxies are the names of the CP's proxies the capabilities read; they
	// count as proxy names the CP must have.
	Proxies []string
}

// Decoder strictly decodes the plugin's YAML node into v: unknown keys are
// errors.
type Decoder interface {
	Decode(v any) error
}

// PluginDeps is what plugins take from the composition root.
type PluginDeps struct {
	Clock         core.Clock
	Logger        *slog.Logger
	Manifests     core.CentralManifests
	ParseManifest nodes.ManifestParser
	// Secrets is the shared resolver of secret refs. Plugins resolve at use,
	// never in Build: the stores are registered after the plugins are built.
	Secrets *secret.Resolver
	// DataDir is the control plane's data_dir, where plugins keep their state.
	DataDir string
}

// Contribution is everything a plugin adds.
type Contribution struct {
	// Source and Differ are nil, or both set.
	Source       core.Source
	Differ       core.Differ
	PollInterval time.Duration
	// NodeTypes are keyed by node type name, which starts with "<name>.".
	NodeTypes map[string]core.NodeType
	// EventTypes are the event types the differ emits, each starting with
	// "<name>."; also set by Offline.
	EventTypes []string
	Linkers    []core.SubjectLinker
	// Describers say in words what the filters of the plugin's event types
	// wait for; their links carry the plugin name as system.
	Describers []core.EventDescriber
	// ScriptFunctions are the functions proxy scripts call, keyed by
	// "<name>.<function>" (github.token).
	ScriptFunctions map[string]cp.ScriptFunc
	// Proxies are the CP proxies the plugin provides, keyed by proxy name,
	// which equals the plugin name or starts with "<name>-".
	Proxies map[string]cp.Proxy
	// ProxyNames is set by Offline: the names of Proxies, which Offline
	// cannot build without clients.
	ProxyNames []string
	GitHost    *GitHost
	// HasGitHost is set by Offline when Build contributes a GitHost, which
	// Offline cannot build without clients.
	HasGitHost bool
	Projects   *ProjectCatalog
	// HasProjects is set by Offline when Build contributes Projects.
	HasProjects bool
	// SecretStore is the plugin's secret store, registered under the
	// plugin's name; nil for none.
	SecretStore secret.Store
	// SecretTTL is how long the store's values are cached (0: the
	// resolver's default).
	SecretTTL time.Duration
	// HasSecretStore is set by Offline when Build contributes a
	// SecretStore, which Offline cannot build without clients.
	HasSecretStore bool
	// NotBuilt is set by Offline when the plugin is missing from this build
	// (compiled out by a build tag): the reason, which Check and Build of
	// such a plugin return.
	NotBuilt string
	UI       []core.UIEntry
	// OnWorkflows is called with the workflows when they are loaded.
	OnWorkflows func(ctx context.Context, workflows []core.Workflow)
}

// GitHost is a plugin's git hosting: the repositories and a file reader.
type GitHost struct {
	Repos []string
	Files nodes.RepoFiles
}

// ProjectCatalog maps the projects of an issue tracker to repositories.
type ProjectCatalog struct {
	// Repos returns the repositories of a project.
	Repos func(project string) ([]string, bool)
	// Project returns the project of a subject; ok is false for subjects the
	// plugin does not own.
	Project func(subject string) (string, bool)
}
