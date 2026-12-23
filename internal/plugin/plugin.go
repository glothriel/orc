// Package plugin is the abstraction GitHub, Jira and Slack sit behind: a
// plugin is named, built from its own config node, and contributes sources,
// differs, event types, node types, subject linkers, script functions, proxies, a git host, worker
// tools and UI metadata only through Contribution. The Registry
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

// SandboxProxy is the sandbox side of a proxy: the gateway the worker serves
// in a sandbox and the environment the sandbox gets for it.
type SandboxProxy struct {
	// Name equals the plugin's name or starts with "<name>/".
	Name string
	// Env returns the environment variables for the gateway's url and the
	// job's token.
	Env func(url, token string) (map[string]string, error)
	// Port is the fixed gateway port (0: any).
	Port int
	// NoToken serves the gateway without a token check.
	NoToken bool
	// Hosts are the exact hosts the proxy claims: plain DNS names, no port
	// (443 only), scheme, path or wildcard. A host belongs to one proxy.
	Hosts []string
	// Daemon lets a daemon of the sandbox (dockerd) use the proxy for the
	// hosts a running job is granted. Such a proxy must work with empty
	// settings, because the daemon has none.
	Daemon bool
}

// SandboxPlugin is implemented by plugins that provide the sandbox side of
// their proxies. SandboxProxies is called with the plugin's config node, or
// a nil Decoder when the plugin is not in worker.yaml; it then returns the
// config-free proxies.
type SandboxPlugin interface {
	SandboxProxies(cfg Decoder) ([]SandboxProxy, error)
}

// PluginSetup is what a plugin returns for one grant: the shell commands the
// worker runs in the job's sandbox right after the grant is issued.
type PluginSetup struct {
	// Commands run one after the other through bash, with the grant's
	// environment; the first failure stops the plugin setup.
	Commands []string
}

// PluginSetupPlugin is implemented by plugins that prepare the sandbox of
// each job, for example a CLI login. PluginSetup is called at each grant with
// the plugin's worker.yaml node (a nil Decoder when the plugin is not in
// worker.yaml, as for SandboxProxies) and the settings of the plugin's own
// granted proxies keyed by full proxy name. It returns no commands when
// nothing is to run. The token is never an argument: commands read the
// variables the plugin's sandbox side sets. The plugin must also provide
// Definitions.PluginSetup, which says what it runs.
type PluginSetupPlugin interface {
	PluginSetup(cfg Decoder, granted map[string]map[string]any) (PluginSetup, error)
}

// AccessPlugin is implemented by plugins that check the settings a job
// declares under sandbox.access.<proxy>. CheckAccess rejects settings for a
// proxy the plugin does not provide.
type AccessPlugin interface {
	CheckAccess(cfg Decoder, proxy string, settings map[string]any) error
}

// WorkerPlugin is implemented by plugins that add tools to the worker.
// Tools is called for a plugin configured under plugins: in
// worker.yaml, with that node; the tunnel is nil when only the config is
// checked.
type WorkerPlugin interface {
	Tools(tunnel core.EgressTunnel, cfg Decoder) (WorkerContribution, error)
}

// WorkerContribution is what a plugin adds to the worker.
type WorkerContribution struct {
	Tools []core.Tool
	// Proxies are the names of the CP's proxies the tools read; they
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
	// Functions is the shared pool of the script functions offered to script
	// plugins. Plugins look up at call time, never in Build: the pool is
	// filled after each Build.
	Functions *FunctionPool
}

// Contribution is everything a plugin adds.
type Contribution struct {
	// Source and Differ are nil, or both set.
	Source core.Source
	Differ core.Differ
	// Hook serves /hooks/<name>; nil for none. The plugin has a source or a
	// hook, not both. It publishes only declared EventTypes with subjects
	// "<name>:*"; Offline never sets it.
	Hook         core.EventHook
	PollInterval time.Duration
	// Listen is nil, or runs in the background for the life of the control
	// plane (a long-lived connection to the vendor). enqueue hands it the
	// references of entities to read; the registry drops those of another
	// source than the plugin. A returned error is logged.
	Listen func(ctx context.Context, enqueue func(core.EntityRef)) error
	// NodeTypes are keyed by node type name, which starts with "<name>.".
	NodeTypes map[string]core.NodeType
	// EventTypes are the event types the differ emits, each starting with
	// "<name>."; also set by Offline.
	EventTypes []string
	Linkers    []core.SubjectLinker
	// Describers say in words what the filters of the plugin's event types
	// wait for; their links carry the plugin name as system.
	Describers []core.EventDescriber
	// ScriptFunctions are the functions proxy scripts and script plugins
	// call, keyed by "<name>.<function>" (github.token).
	ScriptFunctions map[string]cp.ScriptFunc
	// UsedFunctions are the "<plugin>.<function>" names a script plugin
	// declares in uses of its control-plane file; set by script plugins, read
	// offline.
	UsedFunctions []string
	// ScriptClients are the clients extension scripts reach through fetch,
	// keyed by client name, which equals the plugin name or starts with
	// "<name>-"; they have no sandbox side. Offline never sets them.
	ScriptClients map[string]cp.Proxy
	// HasScriptClients is set by Offline when Build contributes
	// ScriptClients, which Offline cannot build without clients.
	HasScriptClients bool
	// HookSecret is the ref of the plugin's own webhook secret, which the
	// hooks of its extensions authenticate with; "" for none. Only a
	// plugin with ScriptClients sets it.
	HookSecret string
	// Extensions are the sources and hooks built from the plugin's scripts;
	// only Registry.Build sets them, from an ExtensionBuilder.
	Extensions []Extension
	// Proxies are the CP proxies the plugin provides, keyed by proxy name,
	// which equals the plugin name or starts with "<name>/".
	Proxies map[string]cp.Proxy
	// ProxyNames is set by Offline: the names of Proxies, which Offline
	// cannot build without clients.
	ProxyNames []string
	// Skills are the skills the plugin provides, keyed by skill name, which
	// equals the plugin name or starts with "<name>-". Offline and Build may
	// both set them (they are plain files, no clients needed).
	Skills  map[string]core.Skill
	GitHost *GitHost
	// HasGitHost is set by Offline when Build contributes a GitHost, which
	// Offline cannot build without clients.
	HasGitHost bool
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
	// Definitions is what the plugin defines for the reference docs and
	// the dump; set by Offline.
	Definitions core.Definitions
	// OnWorkflows is called with the workflows when they are loaded.
	OnWorkflows func(ctx context.Context, workflows []core.Workflow)
}

// GitHost is a plugin's git hosting: the repositories and a file reader.
type GitHost struct {
	Repos []string
	Files nodes.RepoFiles
}

// Extension is what one script of a plugin contributes: its own source and
// differ (a poll), a hook, and node and event types. Key names the script;
// the source and the hook are registered as "<name>.<Key>".
type Extension struct {
	Key string
	// Source and Differ are nil, or both set.
	Source       core.Source
	Differ       core.Differ
	Hook         core.EventHook
	PollInterval time.Duration
	// NodeTypes start with "<name>."; Registry.Build merges them into the
	// contribution's NodeTypes.
	NodeTypes map[string]core.NodeType
	// EventTypes start with "<name>."; Registry.Build merges them into the
	// contribution's EventTypes.
	EventTypes []string
}

// ExtensionBuilder builds the extensions of the plugin called name from
// its scripts, over the script clients of built, the plugin's own
// contribution.
type ExtensionBuilder func(name string, deps PluginDeps, built Contribution) ([]Extension, error)
