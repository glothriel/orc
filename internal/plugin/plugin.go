// Package plugin is the abstraction GitHub, Jira and Slack sit behind: a
// plugin is named, built from its own config node, and contributes sources,
// differs, node types, subject linkers, egress kinds, a git host, edge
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
)

// Plugin is one integration. Name is the plugin's name: its source and
// differ, node type prefix (<name>.), egress kind prefix (<name>:), subject
// prefix (<name>:) and UI system all equal or start with it.
type Plugin interface {
	Name() string
	// Build creates the plugin from its config node and the shared deps.
	Build(deps PluginDeps, cfg Decoder) (Contribution, error)
	// Offline returns the node types and UI metadata only, with no clients,
	// for `orc validate` without a config.
	Offline() Contribution
	// Check decodes and statically checks the config node, with no
	// environment and no clients, for `orc validate --config`.
	Check(cfg Decoder) error
}

// GitHostPlugin is implemented by plugins with a git host. GitFiles builds
// only the file reader of the git host from the config node, with no
// webhook, no labels and no other environment.
type GitHostPlugin interface {
	GitFiles(deps PluginDeps, cfg Decoder) (nodes.RepoFiles, error)
}

// EdgePlugin is implemented by plugins that add capabilities to the edge,
// which has no plugin config: it only has the tunnel.
type EdgePlugin interface {
	Capabilities(tunnel core.EgressTunnel) []core.Capability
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
	// PushGuard reports whether the CP may delete a branch. It is a closure
	// filled once the egress is built.
	PushGuard func(repo, branch string) bool
}

// Contribution is everything a plugin adds.
type Contribution struct {
	// Source and Differ are nil, or both set.
	Source       core.Source
	Differ       core.Differ
	PollInterval time.Duration
	// NodeTypes are keyed by node type name, which starts with "<name>.".
	NodeTypes map[string]core.NodeType
	Linkers   []core.SubjectLinker
	// EgressKinds are keyed by kind, which starts with "<name>:".
	EgressKinds map[string]EgressKind
	GitHost     *GitHost
	// HasGitHost is set by Offline when Build contributes a GitHost, which
	// Offline cannot build without clients.
	HasGitHost bool
	Projects   *ProjectCatalog
	// HasProjects is set by Offline when Build contributes Projects.
	HasProjects bool
	UI          []core.UIEntry
	// OnWorkflows is called with the workflows when they are loaded.
	OnWorkflows func(ctx context.Context, workflows []core.Workflow)
}

// EgressKind builds the upstream of an egress entry; opts decodes the
// kind's own keys of the entry.
type EgressKind func(opts Decoder) (cp.Upstream, error)

// GitHost is a plugin's git hosting: where repositories are cloned from,
// the credential to clone and push, the repositories and a file reader.
type GitHost struct {
	// CloneURL is the base of clone URLs (https://github.com).
	CloneURL string
	Token    cp.Credential
	Repos    []string
	Files    nodes.RepoFiles
}

// ProjectCatalog maps the projects of an issue tracker to repositories.
type ProjectCatalog struct {
	// Repos returns the repositories of a project.
	Repos func(project string) ([]string, bool)
	// Project returns the project of a subject; ok is false for subjects the
	// plugin does not own.
	Project func(subject string) (string, bool)
}
