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

## Script plugins

A script plugin adds an integration as JavaScript files, with no Go build. The files are in `plugins_dir` of `orc.yaml` (default `plugins`, relative to the config file). A complete example, with a config, a workflow and a test, is in [`examples/script-plugin-loki`](https://github.com/glothriel/orc/tree/master/examples/script-plugin-loki).

### Layout

`<name>.js` is the control plane file and `<name>.worker.js` the worker file of the plugin `<name>`; either may exist alone. Other files are ignored with a log line. A name equal to a bundled plugin's or reserved by core fails the load, at start and in `orc validate`. The directory is read once at start: a change needs a restart of the control plane.

### Names

The scripts use bare names. The loader registers them with the plugin name: the node type `loki.query`, the event type `loki.alert`, the capability `loki.logs`, the proxy `loki` (or `loki-*`) and subjects `loki:<service>`. A script cannot name anything outside its plugin; the registry checks it, and `plugin.TestPlugin` runs over a script plugin as over a bundled one.

### Exports

A file is a plain script with top-level `export const`, `export function` and `export async function` declarations; other module syntax is a load error. It runs in goja with no clock, no `Math.random` and no `eval`.

A script plugin must be stateless. A file is compiled once and runs on a pool of runtimes: every call takes an idle runtime or creates a new one, so calls never wait for each other (a slow `fetch` does not hold up a webhook), and the number of concurrent calls is not capped. The top-level code runs once per runtime, so a top-level `let` or `globalThis` value is not shared between calls and may reset at any time. Keep state in the config, the cursor of `poll` or the events.

The inputs of a function are read-only: `cfg`, `params`, `cursor`, `ref`, `prev`, `cur` and the `args` of a worker tool. Each call gets its own deeply frozen copy, so a write, a `delete` or a `push` on an input or anything nested in it throws a `TypeError`, and no call sees what another one tried to change. Reading works as for any object (spread, `JSON.stringify`, `Object.keys`, returning an input as a result); to change a value, copy it first (`{...cfg}`). The objects of the second argument (`{fetch}`, and `req` of `prepare`) are not frozen: `prepare` changes `req`.

A request path with a `..` segment, percent-encoded or not, is refused with 403 before any proxy's `prepare` runs, for every proxy and for the `fetch` of a plugin.

| File | Export | Meaning |
| --- | --- | --- |
| both | `configSchema` | JSON Schema of `plugins.<name>` (orc.yaml for the control plane file, worker.yaml for the worker file), decoded strictly with defaults applied. `format: "ref"` marks a secret ref; a ref in a worker file is a load error. |
| control plane | `eventTypes` | event types by bare name, each with a `summary` and a `data` schema. |
| control plane | `proxies` | proxies by name: `url(cfg)` and `prepare(cfg, {req, secret, refuse})`. |
| control plane | `hook` | `hook(cfg, {headers, body, secret, hmacSha256})`, served at `/hooks/<name>`: returns `{events}`, or with `poll` exported `{entities}`, or `{status: 401}`. |
| control plane | `poll`, `diff`, `fetch` | polling: `poll.interval` (a duration of at least 10s, or a function of the config) and `poll.run(cfg, cursor, {fetch})` return entities; `diff(prev, cur)` returns the events (`prev` is null for a new entity); `fetch(cfg, ref, {fetch})` reads one entity for a ref of `hook`. |
| control plane | `nodes` | node types by bare name: `params` (JSON Schema of the attributes), `ports` and `run(cfg, params, {fetch})`, which returns `{port, output}`. A node run is one durable step. |
| worker | `capabilities` | capabilities by bare name: `params`, `proxies` and `tools(params, cfg)`, whose tools have `call(args, {tunnel})`. |
| worker | `sandboxProxies` | `env(url, token)` of a proxy, for the processes in the sandbox. |

### Host functions

- `fetch(proxy, path, opts)`: requests a proxy of the plugin; resolves to `{status, headers, text(), json()}` for any HTTP status and rejects on a transport error. A node run may call it once.
- `secret(ref)`: resolves a ref on the control plane. Workers have no secrets.
- `hmacSha256(key, body)`: hex digest.
- `tunnel.fetch(proxy, path, opts)`: in a tool of the worker file; reaches only the proxies the capability declares, through the egress tunnel.

### Config

`plugins.<name>` of `orc.yaml` is checked against the schema of `<name>.js`, and `plugins.<name>` of `worker.yaml` against that of `<name>.worker.js`. `orc validate --config orc.yaml --worker worker.yaml` checks both; the worker entries of a plugin with no worker file in `plugins_dir` are skipped, as is the whole check without `--worker`.

### Distribution

The control plane never sends its own file. A worker that has `plugins.<name>` for a name that is not bundled asks the control plane for `<name>.worker.js` through `WorkerService.PluginBundles` before it connects, sending the hash it holds; the control plane answers only what differs. The worker loads the bundle, checks its config against the schema, and registers the capability and the proxies it needs. A bundle that does not load or a config that fails the schema drops that plugin on that worker with a log line; the others keep working. A worker syncs at each connect, so a changed worker file reaches a worker when it reconnects.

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
