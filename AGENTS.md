# Agent rules

These rules apply to every change in this repository, by people and agents.

## Vocabulary

Every concept has one name and every name one meaning, in Go identifiers and
packages, config keys, CLI, API paths and JSON fields, event types, UI labels,
docs and shipped prompts. New names must follow the [glossary](#glossary); a
review checks changes against it. Renames are breaking: no aliases, deprecated
keys, migration notes or "formerly X" text. The one exception: a guide in
`docs/migrations/<version>.md` for each breaking minor release is the only
place that names old forms. The guide mentions a change only when the
behaviour changes very significantly or an operator must migrate by hand (a
config change, for example).

## Plugins

- While all plugins are in this repository, the plugin interface
  (`plugin.Plugin`, `plugin.Contribution`) may be extended. A missing hook is
  added to the interface.
- Code outside a plugin never branches on a plugin's name or on a vendor
  (no `if plugin == "github"`, no vendor-name `switch`). Such a check cannot
  be found by a test, so it is not allowed.
- Every vendor-specific behaviour goes through the interface.
- Only `cmd/` imports `internal/integrations`; a test in `internal/plugin`
  fails otherwise.
- A script plugin (JavaScript files in `plugins_dir`) names things bare; only
  the loader in `internal/scriptplugin` prefixes them, so no script input
  produces a name outside its plugin.
- Everything a plugin contributes carries its name: node types `<name>.*`,
  proxies `<name>` or `<name>/*`, script functions `<name>.*`, subjects `<name>:*`, UI system `<name>`. Each
  plugin runs `plugin.TestPlugin`.

## Existing patterns

Follow the existing patterns, naming and structure of the repository by
default, unless the user asks otherwise. This does not weaken the Vocabulary
and Plugins rules.

## UI prototyping

To build or check a UI view without a control plane, serve it from the mock
backend in `web/src/mock/`, which works only in the Vite dev server:

```sh
cd web && npm run dev -- --port 5199 --strictPort
```

Pick a port that is free; `--strictPort` fails instead of moving to another
one. Open `http://localhost:5199/?mock=1`. The flag is kept for the tab until
`?mock=0`. The `scenario` parameter picks a state of the list: `loading`,
`empty`, `error` or `nochats` (no chats and no chat targets); combine values
with commas (`?mock=1&scenario=empty,nochats`). A path the mock does not
answer gives 501 `not mocked: <METHOD> <path>`.

- To show a new state or field, add or extend a fixture in
  `web/src/mock/data.ts` (typed by `web/src/api.ts`), and a route in
  `web/src/mock/routes.ts` if the view calls a new path, with a case in
  `routes.test.ts`.
- To see the result, write a JSON file of entries (`name`, `url`, and optional
  `actions` of `{click: selector}`, `{fill: selector, value}` and
  `{wait: ms | selector}`) and take screenshots to a directory outside the
  repository:

  ```sh
  echo '[{"name": "list", "url": "http://localhost:5199/?mock=1"},
         {"name": "empty", "url": "http://localhost:5199/?mock=1&scenario=empty",
          "actions": [{"wait": 500}]}]' > /tmp/entries.json
  cd web && node scripts/screens.mjs /tmp/entries.json --out /tmp/screens
  ```

  It writes `<name>.png` per entry and exits 1 on a page error, a console
  error or a failed action. Set `CHROME_BIN` if it finds no Chrome.
- A change of the API (a path, a field, a state) updates the fixtures and the
  mock routes in the same change.

## Glossary

Each term has a definition and what it is not.

A bare "run" is not a term. It is always qualified: workflow run, node run, or
GitHub workflow run.

- **workflow run**: one execution of a workflow, from its start to its end
  (`core.WorkflowRun`). Not an "instance" or a bare "run"; not a node run.
- **child workflow run**: a workflow run that a `map` or `async` node starts,
  linked to its parent by `ParentID`. Not a node run of the `map` or `async` node.
- **workflow**: the YAML graph of nodes and edges that orc runs (`core.Workflow`,
  `workflows_dir`). Not a "definition"; not a GitHub workflow.
- **node**: one step of the graph of a workflow, with a type (`agent`, `shell`,
  `map`, and so on) and parameters. Not an execution of it (that is a node run).
- **node run**: one execution of a node within a workflow run (`NodeRun`,
  `node_runs`), numbered per node by `number` (node run #N of that node). Not a
  "visit", a "node execution" or a "durable step".
- **async node**: the node type `async`: it starts one inline node or a workflow
  in a child workflow run, goes on through `started`, and the child's end comes
  back as the event `async.finished`. Not a `map` node and not a job.
- **job**: what the control plane sends a worker to do (a `shell` command, an
  agent turn). Not a task and not a node.
- **shell**: the node type (`shell`) and job kind that run the manifest's
  `validate` or `setup` commands, or one command, in the workspace of a workflow
  run; its command output is the job event `shell_output`. Not a sandbox, not a
  shell of the user and not a "check".
- **task**: a planned unit of work of an issue (T1, T2, ...). Not a job.
- **worker**: the process on a machine that does the work needing one (git
  worktrees, shell commands, agents, sandboxes), connected to the control plane
  (`worker.yaml`, `orc worker`). Not a machine in general, not a sandbox and not
  an edge.
- **edge**: a transition of a workflow's graph, from a port of a node to
  another node (`workflow.edges`). Not the process on a machine (that is a
  worker).
- **port**: a named exit of a node, which the node run leaves through and which
  an edge of the graph connects to another node (`on`). Not a network port.
- **verdict**: the decision an agent reports at the end of its work (for
  example `approved` or `changes_requested`); the `agent` node leaves through
  the port of that name. Not a port itself and not an outcome such as `failed`.
- **control plane**: the service that keeps state, interprets workflows
  durably, watches GitHub and Jira, and serves the API and UI. Not a worker.
- **sandbox**: an isolated environment (a Firecracker microVM or similar) in
  which the commands and agents of a job run. Not a workspace.
- **image**: the named root filesystem a sandbox boots from, chosen by
  `sandbox.image` and defined by the worker's `sandbox.firecracker.images`
  (`default` is `sandbox.firecracker.rootfs`). Not a docker image, not an
  artifact and not the runner.
- **sandbox owner**: the workflow run whose ID names a sandbox
  (`SandboxRunID`, `SandboxOwner()`): the run itself, or for a child with
  `sandbox: parent` the owner of its parent. Not the parent in general.
- **workspace**: the root directory for manifest commands and agents
  (`ORC_WORKSPACE`). Not a worktree and not a sandbox.
- **worktree**: a git worktree of a repository on a worker, where one workflow
  run works on a branch. Not the workspace.
- **agent**: only the ACP process (a coding agent such as Claude Code), set up
  under `agents.<name>` in worker.yaml. Not a role, not a runner; the `agent` node
  type is the node that runs one.
- **default agent**: the agent a worker starts for an `agent` node without
  `agent`: the one with `default: true` in worker.yaml, else the first in the
  file. Not a setting of the control plane.
- **role**: the persona a prompt gives an agent (developer, reviewer, planner).
  Not an agent.
- **runner**: only the container hosting a Firecracker microVM. Not an agent,
  not a dispatcher, not a GitHub Actions runner.
- **session**: orc's own continuity of one agent's conversation across turns
  within a workflow run (ACP sessions are listed under External terms). Not a
  chat.
- **chat**: the visible record of the messages and tool calls between orc and
  an agent. Not a session.
- **turn**: one prompt sent to an agent and the agent's complete answer. Not a
  node run (a node run may use several turns).
- **concurrency pool**: a named limit on the jobs a worker runs at once
  (`concurrency_pools` in worker.yaml, `ConcurrencyPool` on a job); `heavy` and
  `light` always exist and a node of type `shell` or `agent` picks one with
  `concurrency_pool`. Not the skill pool and not `sandbox.max_running`.
- **grant**: what one job may reach (`core.JobGrant`): a token for the job's
  commands, its sandbox access with settings, its tools and the tool server.
  Revoked when the job ends. Not a credential of a user and not `SandboxGrant`
  (the sandbox's issued URLs and token).
- **sandbox access**: the proxies every process in a job's sandbox may reach,
  by proxy name with settings in `sandbox.access` on an agent (worker.yaml), a
  workflow or a node; the grant is the union, the most specific settings of a
  name win. Not a tool, not the egress tunnel (the transport) and not a proxy.
- **tool**: a named entry an `agent` node grants under `tools` (`jira.read`),
  with parameters; the worker serves its MCP tools (`core.Tool`, `core.MCPTool`)
  through the tool server, and a tool call carries its job to the control plane,
  which checks it. Not a proxy, not an ACP capability and not a node type.
- **proxy**: a named outside service (a model provider, GitHub, Jira, an OCI
  registry) that a sandbox may reach through the control plane's egress tunnel,
  with a control plane side and a sandbox side. Plugins provide them (`anthropic`,
  `openai`, `github`, `github/actions`, `jira`, `oci/<registry>`); a plugin's proxy is named `<plugin>` or `<plugin>/<key>`;
  a deployment can write one in the control plane's `proxies` (a name without `/`; a `url` and a `prepare` script, reading
  `grant.access`) and in the worker's `sandbox.proxies` (an `env` script). Not the
  gateway itself and not the tool server. A tool reaches a proxy only by the
  proxies it declares.
- **gateway**: the worker's endpoint inside a sandbox (`127.0.0.1:<port>`): the
  entrance and the tool server. Checks the
  grant's token. Not the proxy (the config entry) and not the sandbox.
- **entrance**: the gateway `entrance` at the fixed port `core.EntrancePort`, an
  HTTP `CONNECT` endpoint that `HTTPS_PROXY` names: it decrypts the hosts a
  granted proxy claims and tunnels every other host undecrypted. Not a proxy
  and not the tool server; the host driver has none.
- **daemon token**: the token of the daemon of a sandbox (dockerd), made with the
  sandbox and kept as long as it lives; it acts only for proxies with `Daemon`,
  on hosts a running job is granted, with no job, push or settings. Not a job's
  token.
- **sandbox CA**: the certificate authority the worker makes in memory for one
  sandbox, whose certificate the sandbox trusts and whose key never leaves the
  worker. Not a public CA.
- **CA bundle**: the file `ORC_CA_BUNDLE` names in a sandbox: the public CAs
  plus the sandbox CA. Not the sandbox CA's certificate alone (`ORC_CA_CERT`).
- **blocked address**: an address the worker's dials and the firecracker NAT
  refuse for a sandbox (`sandbox.blocked_cidrs`; loopback and unspecified
  addresses always). Not a denied proxy.
- **tool server**: the sandbox's own `orc` MCP server, served by the worker through
  a gateway (for example `submit_result`, and the granted tools). Not a proxy.
- **plugin**: a package that adds one integration (GitHub, Jira, Slack, Discord, Webhook, Anthropic, OpenAI, 1Password, Bitwarden, OCI registries, RSS and Atom feeds) to orc
  through `plugin.Plugin`: it contributes sources, differs, node types, subject
  linkers, event describers, script functions, proxies, secret stores, a git host, tools and UI metadata, all
  carrying its name. Not a node type, not an agent and not a worker.
- **plugin setup**: a command a plugin returns (`plugin.PluginSetupPlugin`) for the
  worker to run in a job's sandbox at each grant, right after the grant is
  issued. Not the manifest's `setup` (a command of `.orc/repo.yaml`) and not a
  proxy's `env` (the variables of its sandbox side).
- **script plugin**: a plugin written as JavaScript files in `plugins_dir`
  (`<name>.js` for the control plane, `<name>.worker.js` for workers), loaded
  by `internal/scriptplugin` into a `plugin.Plugin` that carries its name like
  a bundled plugin. Not a bundled plugin (Go, built into the binary), not an
  **extension**, not a **skill** and not a script of a proxy's `prepare`.
- **extension**: one JavaScript module in `plugins.<name>.scripts` of orc.yaml
  that adds nodes, event types, a poll or a hook to a bundled plugin that has a
  script client (`plugin.Extension`). Not a script plugin (its own plugin
  with its own name), not a **skill** and not a script of a proxy's `prepare`.
- **script client**: what a bundled plugin contributes
  (`Contribution.ScriptClients`) so that the `fetch` of its extensions reaches
  the vendor's API with the plugin's credentials. Not a **proxy** (it has no
  sandbox side and is never granted to a job) and not a client of the user.
- **script function**: a Go function a plugin contributes
  (`Contribution.ScriptFunctions`), called as `<plugin>.<function>()` in
  scripts. `proxies:` scripts of orc.yaml call any of them; a script plugin
  calls the ones it declares in `uses`, which is only for its control-plane
  file (not worker files, not extensions). Not a node type, not a proxy.
- **skill**: a directory with a `SKILL.md` and text files beside it, which an
  agent loads on demand (`core.Skill`), picked by name with `skills`. Not a
  role, not a node type and not a tool of the tool server.
- **skill pool**: the skills available by name, from `skill_pool` in orc.yaml,
  worker.yaml and `.orc/repo.yaml`, from plugins and from the repository's own
  skill directories (`core.SkillPool`). Not the selection (`skills`).
- **tag**: a git tag, a name for one commit, pushed by `git.tag`. Not a task,
  not a label, not an **OCI tag** and not a **ref** (the secret's `<store>:<key>`).
- **OCI tag**: a name for a manifest digest in a repository of an OCI registry,
  watched by the `oci` plugin (event `oci.tagged`). Not a git **tag**, not a
  **ref** and not an image (say **artifact**).
- **ref**: `<store>:<key>`, the value of a config key or of `secret(...)` that
  says where a secret is (`env:NAME`, `opconnect:vault/item/field`, `bwserve:<item>/<field>`, `bwcli:<item>/<field>`).
  Never the secret itself, and not a git ref.
- **secret store**: what a ref's `<store>` names: `env` (built in) or a plugin
  that contributes a store (`opconnect`, `op`, `bwserve`, `bwcli`); the control plane resolves refs through
  it lazily and caches values for `cache_ttl`. Not a vault or a workspace file.
- **`anthropic`, `openai`**: the plugins for the model providers; each provides
  the proxy of its name and holds the API key (`api_key`, for anthropic also
  `oauth_token`) on the control plane.
- **`opconnect`, `op`, `bwserve`, `bwcli`, `oci`**: the plugins for 1Password through a
  Connect server (`opconnect:` refs), 1Password through the SDK (`op:` refs,
  only in a build with `-tags op`), Bitwarden
  through `bw serve` (`bwserve:` refs), Bitwarden through `bw` run with a
  password file (`bwcli:` refs) and OCI registries (the read-only proxy
  `oci/<name>` per entry of `plugins.oci.registries`,
  and the event `oci.tagged` for the **OCI tags** of the repositories in `watch`). "1Password" and "Bitwarden" are display titles; the names are the
  store prefixes.
- **`feed`**: the plugin for RSS 2.0 and Atom 1.0 feeds: the **feeds** of
  `plugins.feed.feeds` in orc.yaml, each read by its name.
- **feed**: one RSS or Atom feed, named in `plugins.feed.feeds` (its `url` and
  `headers` live only there). Not a GitHub workflow, not a plugin and not an
  event.
- **feed item**: one entry of a feed (RSS `item`, Atom `entry`), with an id, a
  time, a title, a link and an author. Not an issue and not an event.
- **subject**: the thing a workflow run is about (an issue, a pull request, a
  Jira ticket). Not the repository.
- **issue**: a GitHub issue or Jira ticket, the usual subject. Not a task.
- **event**: something that happened (a webhook, a node run ending, a human
  comment) that is recorded and can be waited for or can trigger a workflow run.
  Not a log line.
- **event hook**: what a plugin contributes (`core.EventHook`) to serve
  `/hooks/<name>` when its webhook carries the event itself; it returns a
  result and events, which are published only when something takes them. Not a
  source (which returns entity references to fetch) and not a trigger.
- **trigger**: the rule that starts a workflow run when an event matches. Not
  the event itself.
- **lock**: the key a trigger's `lock` renders from an event; at most one
  workflow run of a workflow is active per key (`workflow_run_locks`). Not a
  mutex of the code and not the subject.
- **artifact**: a file a workflow run or a build produces and keeps (for
  example a boot artifact in the registry) or the content of an OCI registry
  (an image, a chart) that a tag names. Not a worktree file.
- **cache**: a name in `sandbox.caches` with the path where its content appears
  in a sandbox; the name is the whole key and the workflow picks it. Not a
  cache disk, not an artifact and not `sandbox.firecracker.cache` (the directory
  of pulled artifacts).
- **cache disk**: the sparse ext4 file of the worker's pool that holds a cache's
  content (`<root>/cache-pool`, `sandbox.cache`), attached to a sandbox as a
  drive and mounted at `/cache/<name>`. Not a cache (the name), not an image and
  not the sandbox's writable disk (`vdb`).
- **lease**: the claim of a sandbox owner on a cache disk, from its creation until
  the release returns the disk to the pool or discards it. Not a job's lease of the
  sandbox (`BeginJob`) and not a lock.
- **budget**: a counter on a node port that, when spent, routes to the
  `exhausted` port. Not a cost limit.
- **escalation**: ending a workflow run as failed or waiting for a human, with
  the `failure` variable explaining why. Not a retry.

### External terms

Vendor or protocol identifiers that stay as they are, and the orc term each
maps to:

| External term | Where | Orc term |
| --- | --- | --- |
| DBOS workflow | DBOS `WorkflowID`, the durable function | workflow run |
| DBOS instance | the DBOS process or executor | control plane |
| DBOS step | a durable step of a DBOS workflow, in code | part of a node run |
| ACP session | the Agent Client Protocol's `sessionId` | session |
| Discord Gateway | Discord's websocket API, in `internal/integrations/discord` | none: always "Discord Gateway" |
| GitHub workflow | a GitHub Actions workflow file | none: always "GitHub workflow" |
| GitHub workflow run | one execution of a GitHub workflow | none: always "GitHub workflow run" |
| Atlassian API gateway | `api.atlassian.com/ex/jira/<cloudId>`, the address of the Jira REST API for a token with scopes (`plugins.jira.api_url`) | none: always "Atlassian API gateway" |
| Firecracker guest | the microVM Firecracker runs | sandbox |
| Firecracker runner | the container hosting the microVM | runner |
| ACP capabilities | `acp.AgentCapabilities`, `McpCapabilities`, `SessionCapabilities`, `cmd/fakeagent` | none: always "ACP capabilities"; orc's granted MCP tools are **tools** |
| `EgressService` | gRPC service of the egress tunnel (`proto/orc/v1`) | egress tunnel |
| `WorkerService` | gRPC service between the control plane and a worker | none: the protocol between control plane and worker |
