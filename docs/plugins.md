# Plugins

A plugin adds one integration to the control plane through `plugin.Plugin`. GitHub, Jira, Slack, Discord, Webhook, Anthropic and OpenAI (model proxies), 1Password through Connect (`opconnect`), Bitwarden (`bwserve`, `bwcli`) and `oci` are the bundled plugins. `op` (1Password through the SDK) is bundled only in an orc built with `-tags op`; a default build knows the name and rejects `plugins.op` and `op:` refs.

## Configuration

Plugins are configured under `plugins:` in `orc.yaml`, by plugin name. A plugin that is not listed is off: its node types do not exist and validation says so.

```yaml
plugins:
  slack:
    bot_token: "env:SLACK_BOT_TOKEN"
    signing_secret: "env:SLACK_SIGNING_SECRET"
```

- The keys of a plugin are decoded strictly: an unknown key is a config error.
- An unknown plugin name fails with the list of bundled plugin names.
- `orc validate` without `--config` registers the node types of every bundled plugin; with `--config` only those of the configured ones.

## The contract

A plugin implements `plugin.Plugin` (`internal/plugin`):

- `Name()`: the plugin's name. Everything it contributes carries it: node types `<name>.*`, script functions `<name>.*`, subjects `<name>:*`, UI system `<name>`. The names `chat`, `git` and `repos` belong to core.
- `Build(deps, cfg)`: builds the plugin from its config node and returns a `plugin.Contribution`: source and differ (together), poll interval, a background listener (`Listen`: runs for the life of the control plane, for a plugin that holds a long-lived connection; it enqueues references through a callback that drops those of another source, and a returned error is logged), node types, subject linkers, script functions, a git host, proxies, UI metadata. `Contribution.Proxies` maps a name to a `cp.Proxy` that the control plane serves like a `proxies` entry of `orc.yaml`, so the plugin's users write no entry (the jira plugin gives the proxy `jira`; `anthropic`, `openai`, `github`, `github-actions` and `oci-<registry>` are the others; a hand-written proxy may not take such a name); its name equals the plugin name or starts with `<name>-`. `Contribution.ScriptFunctions` maps `<name>.<function>` to a `cp.ScriptFunc` that `prepare` scripts of the CP's `proxies` call as `<name>.<function>()` (the github plugin gives `github.token()`); each gets the request's context with a 30-second deadline. `Offline` contributes none.
- Skills: `Contribution.Skills` maps a skill name (the plugin name or `<name>-*`) to a `core.Skill`; the registry checks the name and the skill strictly (a `description` is required), and `Offline` and `Build` may both set it.
- `Capabilities(tunnel, cfg)` (optional, `WorkerPlugin`): the worker side. For a plugin configured under `plugins:` in `worker.yaml` it returns capabilities (the jira plugin gives `jira.read` and `jira.write`, with an empty `plugins.jira`) and the names of the CP proxies they read, which the worker sends when it connects.
- `SandboxProxies(cfg)` (optional, `SandboxPlugin`): the sandbox side of the plugin's proxies on the worker, one `plugin.SandboxProxy` per proxy: the `env` function (variables from the gateway's `url` and the job's `token`), an optional fixed port and an optional no-token flag. It gets the plugin's node of worker.yaml, or nil when there is none, and then returns the config-free proxies (`anthropic`, `openai`, `github`); `oci` and `github.workflow-run-logs` need a node. A proxy without a sandbox side (`github-actions`) lists none. With the `host` driver plugin proxies get no gateway.
- `CheckEgress(cfg, proxy, settings)` (optional, `EgressPlugin`): rejects settings a job gives a proxy of the plugin under `sandbox.egress` (a repository outside `plugins.github.repos`, any settings for a proxy that takes none). `orc validate` and start-up call it with the plugin's config node and skip values with a template; the dispatcher checks the rendered ones.
- `GitProxy()` (`GitHostPlugin`): the name of the git host's proxy (`github`) for the workspace's own repositories; exactly one bundled git host plugin must provide it. Core passes the name on and never names the plugin.
- `Offline(cfg)`: node types, proxy names and UI metadata only, with no clients, for `orc validate` without a config; it gets the config node, so a plugin whose proxies depend on it (`oci`) lists them.
- `Check(cfg, refs)`: decodes and statically checks the plugin's config and every ref key with the `secret.Checker` `refs`, with no environment and no clients; `orc validate --config` runs it for every configured plugin.
- `GitFiles(deps, cfg)` (optional, `GitHostPlugin`): builds only the file reader of the git host, so validation does not need unrelated environment variables.

Code outside a plugin never branches on a plugin's name. A missing hook is added to the interface.

## Adding a plugin

In this repository or a fork:

1. Create `internal/integrations/<name>/plugin.go` with `Plugin()`; build the source, differ and node types from the config node.
2. Add one line to `bundledPlugins` in `cmd/orc/plugins.go`.
3. Run `plugin.TestPlugin(t, Plugin(), built)` in a test, with `built` the contribution of `Build` with a test config.
4. Define the plugin's documentation in Go, as described below.

## Documenting a plugin

Reference pages are generated by `orc docs generate` from definitions in Go; a plugin never edits `docs/`. The plugin attaches:

- **Definitions** through the contribution (and `Offline`): config pages (the `PluginConfig` struct, with a `doc` tag on every field), event types with their `data` fields, node types with parameters and ports, capabilities, proxies, secret stores and script functions with their arguments. Names carry the plugin name.
- **Prose** as Markdown files embedded from a `doc/` directory of the plugin (`go:embed`): the setup narrative of the plugin and the text of its pages.

The generator writes one page per plugin in `docs/reference/plugins/<name>.md`, and a page per node type, event type, capability and config under `docs/reference/`. `plugin.TestPlugin` checks the definitions against what `Build` contributes, and `orc docs generate --check` (part of `validate` and of CI) fails when a generated page is stale. Only pages with no Go source are written by hand, and are listed in `internal/reference/nav.go`.
