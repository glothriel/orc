# Writing workflows

A **workflow** is one YAML file in the workflows directory. orc
runs it as a graph of **nodes**: each node does one thing (an agent turn, a
check, a GitHub call, a wait for an event, ...) and leaves through a **port**;
`on` maps ports to the next node. This page documents the file. The node
types are in [nodes/](reference/nodes/README.md), events in the [event reference](reference/events/README.md), the
internals in [ARCHITECTURE.md](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md).

Check a workflow (or a whole directory) without running anything:

```sh
orc validate path/to/workflows        # every workflow in the directory
orc validate path/to/workflows/task.yaml
```

Problems are printed as `file:line: message`.

Test a workflow offline with `orc test`: see [testing.md](testing.md).

## The workflows directory

```
workflows/
  task.yaml          one workflow per file; the name equals the file name
  prompts/           text files (referenced by templates and nodes)
  schemas/           JSON schemas (input, agent results)
  lib/               JavaScript helpers, available in templates and scripts
```

Every `.yaml` file of the directory is a workflow.

### Hash pinning

The hash of a workflow covers its YAML **and every file** under
`prompts/`, `schemas/` and `lib/`. When you change any of
them, new workflow runs start with the new hash; **a running workflow run stays
pinned to the hash it started with** and never sees the change. To move an
workflow run to a new version, start a new one.

## The file

```yaml
version: 1
name: task                   # equals the file name (task.yaml)
title: "{{input.event.data.summary}}"
trigger:
  on: jira.label_added
  match: { label: agent, author: humans }
input: { type: object, required: [subject, event] }
vars: { round: 1 }
budgets: { fix: { max: 2 } }
defaults: { on: { failed: bad, exhausted: bad } }
workspace: { repo: "{{input.event.data.repo}}", branch: "bot/{{input.subject}}" }
output: { summary: "{{nodes.develop.summary}}" }
nodes:
  develop: { type: agent, prompt: "Implement it", on: { done: done } }
  done: { type: end }
  bad: { type: end, status: failed }
```

Unknown keys are errors. The **first node** in `nodes` is where the workflow run
starts; every node must be reachable from it.

### Top-level keys

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `version` | number | yes | Must be `1`. |
| `name` | string | yes | Must equal the file name without `.yaml`/`.yml`. |
| `title` | string | no | Template of the workflow run title shown in the UI next to the subject, e.g. `"{{input.event.data.title}}"`. Only `input` is in scope; rendered by the control plane whenever it serves a workflow run. Empty when absent or when it does not render. |
| `trigger` | mapping | no | Starts workflow runs from events, see below. |
| `interrupt` | mapping | no | Events that interrupt running workflow runs, see [`interrupt`](#interrupt). |
| `input` | mapping | no | JSON schema of the workflow run input, inline or `{ $ref: schemas/x.json }` (the file must exist). Without it any input is accepted. |
| `vars` | mapping | no | Initial workflow run variables (`vars.<name>` in expressions); changed by `set` and by `script` results. |
| `skills` | list of strings | no | Names of [skills](#skills) from the skill pool that every `agent` node of the workflow gets; added to the node's own `skills`. |
| `budgets` | mapping | no | Named retry counters, see [Budgets](#budgets). |
| `defaults` | mapping | no | Only `on` is allowed: ports every node falls back to. |
| `workspace` | mapping | no | Default workspace of worker nodes, see [Workspace](#workspace). |
| `sandbox` | mapping | no | `image` (the default [image](#sandbox-image) of the sandbox), `caches` (see [Sandbox caches](#sandbox-caches)) and `access` (a mapping from proxy name to settings, templated; merged with the node's, the node winning per name) for nodes that run a job. |
| `output` | mapping | no | Templates rendered when the workflow run ends; the result of the workflow run. |
| `nodes` | mapping | yes | Non-empty mapping of node id to node. |

### `trigger`

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `on` | string | yes, unless `cron` | An [event type](reference/events/README.md#event-types). |
| `match` | mapping | no | Filter on the event, see [match syntax](reference/events/README.md#match). Values may be templates; `event` is the only name in scope. |
| `lock` | string | no | A template (`event` is the only name in scope) for a lock key: orc starts at most one workflow run at a time per workflow and key, whatever the subject. Not with `cron`. See below. |
| `cron` | string | yes, unless `on` | A five-field cron expression (minute, hour, day of month, month, day of week; no seconds, no `CRON_TZ=` prefix). Cannot be combined with `on` or `match`. |
| `timezone` | string | no | An IANA timezone name (for example `Europe/Warsaw`) in which `cron` is read; only with `cron`. |

A trigger has either `on` (with an optional `match`) or `cron`:
`trigger: { cron: "0 9 * * 1-5", timezone: Europe/Warsaw }`.

When a matching event arrives and the workflow has **no running workflow run
for the same subject** (e.g. `jira:ABC-1`), orc starts one. The workflow run
`input` is `{ subject, event }`: `input.subject` is the event subject and
`input.event` the whole [event](reference/events/README.md#the-event) (`input.event.data.*`).
An input that the `input` schema rejects starts nothing (it is logged). The
workflow run id is deterministic per event, so a redelivered event does not start
a second workflow run. The event that started a workflow run counts as consumed:
no `wait` of that workflow run takes it.

With `lock`, the control plane renders the key from the event and starts a
workflow run only when no workflow run of the workflow holds that key; the
subject plays no part in that check. A workflow run holds the key until it ends
in any way. A key that fails to render or renders empty starts nothing (it is
logged); it never falls back to the subject. Later events of the incident
still reach the running workflow run through its `wait`:
`trigger: { on: slack.message, lock: "{{event.data.thread}}" }` starts one
workflow run per Slack thread.

With `cron`, the control plane starts one workflow run at every fire of the
expression, read in `timezone` (default UTC). The workflow run `input` is
`{ subject: "cron:<workflow>", event: { type: "cron.fired", data: { scheduled_at } } }`
(see [the cron fire](reference/events/cron.fired.md)). A fire while a workflow run
with that subject is running starts nothing (it is logged), and so does an
input that the `input` schema rejects. Fires missed while the control plane
was down are not run. The schedule is read when the control plane starts, so
a changed or new `cron` or `timezone` applies after a control plane restart.

Workflow runs can also be started with `POST /api/workflow-runs` or the UI, with an
input of your own; such workflows may omit `trigger`.

### `interrupt`

```yaml
interrupt:
  event:
    - { type: github.issue_closed, match: { author: humans } }
```

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `event` | list | yes | Non-empty list of `{ type, match }`, the form of the `event` list of [`wait`](reference/nodes/wait.md): unique types, `match` a mapping of literal values (no templates), see [match syntax](reference/events/README.md#match). |

An event that matches an entry interrupts the workflow runs of this workflow
whatever node they are in, the same interrupt as the UI button and
`orc interrupt`. The workflow handles it with the `interrupted` port of its
nodes (or `defaults.on.interrupted`), see [Ports](#ports). Without `interrupt`
nothing changes.

To stop a workflow run when a label is taken off, name the removal event, for example `{ type: github.issue_label_removed, match: { label: "orc:spike" } }` (a removal of an issue label; the event types are in the [events reference](reference/events/README.md)).

### Node ids

Ids match `^[a-z][a-z0-9-]*$` (lowercase, digits, dashes).

### Common node keys

Every node has these keys; the rest depend on the `type`.

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `type` | string | yes | A registered [node type](reference/nodes/README.md). |
| `on` | mapping port -> node id | per type | Where each port leads. A port the node type has and `on` and `defaults.on` both omit is an error. |
| `set` | mapping | no | Templated updates of `vars`, see [`set`](#set). |
| `budget` | string | no | Name of an entry of `budgets`; adds the `exhausted` port. |
| `workspace` | mapping | no | Overrides the workflow's workspace for this node (worker nodes only; other types reject it). |
| `sandbox` | mapping | no | `{ image: <template>, caches: <template or mapping>, access: {<proxy>: {<settings>}} }`: overrides the workflow's image and entries of caches and access for this node; `access` only on `agent` and `shell` (nodes that run a job only; other types reject it). On `map` it is the string `own` or `parent`, see [`map`](reference/nodes/map.md). |

### Ports

A node leaves through exactly one **port**: a named exit that an edge of the graph (an entry of `on`)
connects to another node. The ports are `done`, `pass`/`fail`, the type of an event, `failed`, `exhausted`,
the name of a verdict (what an `agent` reports at the end of its work, for example `approved` or
`changes_requested`), ... A verdict is not a port itself: the `agent` node leaves through the port of that name.
Each node page lists its ports.
Two ports are special:

- `failed` / `exhausted` record the `failure` value (below). A later success
  of the same node clears it.
- `interrupted` exists on **every node except `end`** but is optional: when
  `orc interrupt` (or the API) stops a workflow run gracefully, the node in
  progress leaves through `interrupted`. With no route, the workflow run ends
  `interrupted`; with one, the route runs as ordinary nodes (any node, no
  timeout) and whatever end it reaches, the workflow run ends `interrupted`.
  `orc terminate` stops a workflow run for good and takes no route.

### `defaults.on`

`defaults: { on: { failed: bad, exhausted: bad, interrupted: bad } }` gives
every node the same route for a port it does not map itself. A node's own
`on` wins. The targets must exist. Use it so each node does not repeat the
failure route.

### Budgets

```yaml
budgets:
  fix: { max: 2, reset_on: [next-task] }
```

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `max` | integer >= 1 | yes | Node runs allowed. |
| `reset_on` | list of node ids | no | Running one of these nodes sets the counter back to zero. |

A node with `budget: fix` counts a node run each time it runs. When the counter
has reached `max`, the node does **not run**: it leaves through the
`exhausted` port instead (which must be connected, directly or through
`defaults.on`) and `failure.budget` says which budget it was. Several nodes
may share one budget.

### `set`

```yaml
check:
  type: shell
  run: validate
  set: { last_check: "{{nodes.check.output}}" }
  on: { pass: done, fail: fix }
```

`set` is a mapping of `vars` name to a template. It is rendered **after the
node ran and its output is recorded**, so `nodes.<this node>` is already the
new output, and then merged into `vars` (replacing the named variables). It
applies whichever port the node left through. If rendering fails, the node
leaves through `failed`. A `script` node can also return `vars`, applied the
same way before `set`.

### Cycles

A cycle (a loop back to an earlier node) must pass through **a `wait` node or a
node with a `budget`**, otherwise validation fails with
`cycle without a budget or wait node`. `interrupted` edges do not count as
cycle edges (a workflow run takes one at most once). A loop such as
`develop -> check -> fix -> check` is typically bounded by a budget on `fix`.

## Expressions and templates

Any string value that contains `{{ ... }}` is a **template**. Between the
braces is a JavaScript expression (ES5 plus most ES6: arrow functions,
`map`, `filter`, template-free string concatenation, ...).

```yaml
prompt: "Implement {{input.event.data.issue}}: {{input.event.data.summary}}"
items: "{{vars.tasks}}"                       # the whole value: keeps its type
label: "round {{vars.round}} of {{vars.max}}"  # mixed: the result is a string
```

- A string that is **exactly one** `{{...}}` keeps the type of the value (a
  list stays a list, a number a number, an object an object). Mixed with
  other text, every expression is converted to a string (objects as JSON).
- Templates work inside lists and mappings recursively, e.g. in
  `trigger.match`, `workspace`, `output`, `set` and any node key marked
  *templated* on its node page.
- Which keys are templated is per node type; see the Keys table of each page.
  Keys that are not templated are literal, braces and all.
- A template is checked while validating (it compiles, and `nodes.X`
  references name existing nodes). Whether it evaluates correctly depends on
  the data and shows up when the workflow run runs.

### Scope

| Name | Value |
| --- | --- |
| `input` | The workflow run input (for a triggered workflow run `{ subject, event }`). |
| `vars` | The workflow run variables: `vars` defaults, `set`, `script` results. |
| `nodes.<id>` | The **last output** of each node that has run (see the node page for its fields). An event is read as `nodes.<wait id>`, the output of the `wait` that took it (see [the event](reference/events/README.md#the-event)). A node not run yet has no entry (`undefined`). For an id with a dash use `nodes["check-plan"]`: `nodes.check-plan` is a subtraction in JavaScript. |
| `now` | The start of the current node run as an RFC 3339 UTC string, e.g. `"2026-12-08T10:00:00Z"`; a replay sees the same value. `Date.parse(now)` gives milliseconds. `Date.now()` stays denied. |
| `failure` | The last failure, `null` when there is none: `node`, `number`, `port`, `budget` (`{name, max}` when the port is `exhausted`, else `null`) and `error`. Lets a workflow explain an escalation. |
| `item` | Only inside the keys of a `map` node that are rendered per item (`key`, `needs`, `group`, `with`). |

In `trigger.match` only `event` is in scope, in `title` only `input`.

Built-in helpers: `unique(list)`, `values(object)`, `keys(object)` plus
everything in your `lib/`. Evaluations are deterministic and limited: no
`Date.now`, `new Date()`, `Math.random`, `Function` or `eval` (they throw) and a 2 second timeout.

### YAML quoting

`{` starts a YAML mapping, so **quote** every template that begins with
`{{`:

```yaml
items: "{{vars.tasks}}"      # right
items: {{vars.tasks}}        # wrong: YAML reads a mapping, validation fails
```

Quote templates containing `: ` or `#` too. Use a block scalar (`|`) for
multi-line prompts; inside `|` blocks quotes are not needed.

### Scripts vs templates

Use a template for a single value. Use a **`script` node** when you need
statements, branching on several ports or returning several vars:

```yaml
check-plan:
  type: script
  code: |
    var bad = nodes.plan.tasks.filter(t => !t.repo);
    if (bad.length) return { port: "invalid", output: { bad: bad } };
    return { port: "ok", vars: { tasks: nodes.plan.tasks } };
  on: { ok: develop, invalid: bad }
```

`code` is the body of a function (it needs `return`) with the same scope. It
returns `{ port, vars?, output? }`: `port` must be a key of the node's `on`,
`vars` are merged into `vars`, `output` is `nodes.<id>.output`. It runs on the
CP as part of a node run. See [reference/nodes/script.md](reference/nodes/script.md).

### `lib/`

Every `.js` file under `lib/` is loaded before each evaluation, in file name
order, so its functions are available by name in templates and scripts
(`validatePlan(...)`, `renderResults(...)` in `examples/lib/demo.js`). Libraries
must compile (`orc validate` checks) and are subject to the same limits as
expressions. They are part of the hash.

## What runs where

- **Control plane (CP):** templates and scripts are always evaluated on the
  CP, and the nodes of the CP side run there (each [node page](reference/nodes/README.md)
  says where its node runs). The CP holds the integration credentials.
- **Worker:** the nodes that work in the workspace (`agent`, `shell` and the `git.*`
  nodes) run on a worker. The CP renders their templates first and
  sends the finished values, so a worker never sees your expressions or
  `lib/`.

A node run is durable: after a crash or restart the workflow run continues at
the node it was in.

## Skills

A skill is a directory with a `SKILL.md` and text files beside it, which an
agent loads on demand. Skills are available by name from the skill pool.
`skills` lists names from the pool: a name must be a valid skill name
(lowercase letters, digits and dashes, at most 64 characters).

- The top-level `skills` gives every `agent` node of the workflow those skills.
- The `skills` attribute of an [`agent`](reference/nodes/agent.md) node adds to them.

The job of an agent node gets the sorted union of both lists, without
duplicates.

## Sandbox access

`sandbox.access` grants a job's sandbox the proxies it may reach, a mapping from proxy name to settings. It is accepted on the workflow, on `agent` and `shell` nodes and, in worker.yaml, on `agents.<name>.sandbox.access`; `map` and the other node types reject it. Values are templates, rendered when the node runs.

```yaml
sandbox:
  access:
    github: { read: ["{{input.event.data.shared_repo}}"] }   # whole workflow
nodes:
  docs:
    type: agent
    sandbox:
      access:
        github: { push: [{ repo: acme/api, branch: docs-bot }] }   # this node only
        oci/acr: {}
```

- A job's grant is the union of the agent's, the workflow's and the node's `sandbox.access`. For one name the most specific settings win: node, workflow, agent. A `shell` node has no agent part.
- Without `sandbox.access` a job gets only the git host's proxy (`github`) for the workspace's own repositories and the tool server. Grants are per job and end with it, and a job gets the environment of its granted proxies only.
- Names are the plugins' proxies (`anthropic`, `openai`, `github`, `github/actions`, `jira`, `oci/<registry>`) and the entries of the CP's `proxies`. A request through a proxy the job was not granted answers 403 naming the missing `sandbox.access` entry.
- `orc validate` and start-up reject an unknown name, settings the plugin rejects, a plugin that is not configured, and (with `--worker`) a hand-written proxy missing from `sandbox.proxies`. Templated values are checked when the job is dispatched; the dispatcher also fails a job whose worker lacks a hand-written proxy.
- The node panel of an `agent` node shows a collapsed `Setup` block (see [`agent`](reference/nodes/agent.md#setup-in-the-node-panel)). The workflow run page also shows each job's sandbox access and tools in its transcript. The host driver accepts `sandbox.access` but does not enforce it.

## Sandbox caches

`sandbox.caches` names caches, a mapping from cache name to a path in the sandbox, on the workflow and on a node that runs a job. A new sandbox starts cold; with caches the worker mounts a [cache disk](setup/sandboxes.md#caches) of each name at its path, so the next sandbox sees the warm directories (a Cargo registry, `target/`, `/var/lib/docker`) with no change to Compose, a Dockerfile or a build command.

```yaml
sandbox:
  caches: "{{cachesOf(input.task.repo)}}"   # or a literal mapping
nodes:
  build:
    type: shell
    sandbox:
      caches: { target-api: api/target }       # node entries replace workflow entries of the same name
```

- The value is a template, rendered when the node runs, to a mapping of name to path. The node's entries replace the workflow's of the same name. `orc validate` rejects a literal that is invalid.
- A name is a slug (`^[a-z0-9][a-z0-9-]{0,30}$`). **The name is the whole key**: every workflow run that names it uses the same pool of disks, so the workflow decides what to trust. Untrusted work gets other names or `{}`.
- A path is absolute (`/var/lib/docker`, `/home/orc/.cargo/registry`), starts with `~` (the build user's home) or is relative. A relative path starts at the node's working directory and needs a workspace; in a workspace of several repositories it must start with a repository's link name and is mounted in that repository's worktree.
- An empty path, a duplicate or overlapping path and a `.git` component fail the node. A relative path that is, or lies in, a symlink leaving the workspace root fails the node, and so does one that hides a tracked file or a directory with tracked files.
- A sandbox has at most 8 caches, counted over all those attached to it, those added later too. A job that would exceed it fails the node with the limit in the message.
- A job of the sandbox owner that names a cache the sandbox lacks adds it: when no job holds the sandbox, it stops without a snapshot, the disk is attached and it boots cold (processes are lost, files stay). A `sandbox: parent` child naming a missing cache fails, as it does for images, and so does a name already attached at another absolute path.
- Without `sandbox.cache` in worker.yaml, or with the `host` driver, the caches are ignored (a warning once); the node runs cold.

## Sandbox image

`sandbox.image` names the image the sandbox boots from, on the workflow and on
a node that runs a job:

```yaml
sandbox: { image: "{{input.event.data.stack}}" }   # workflow default
nodes:
  build:
    type: shell
    sandbox: { image: rust }                         # this node only
```

- Precedence: the node, the workflow, the image the parent workflow run took
  (a child of `map` with `sandbox: own`), then `default`. Without any of them
  nothing changes.
- The value is a template, rendered when the node runs. A value that renders
  empty or is not an image name (`^[a-z0-9][a-z0-9-]{0,30}$`) fails the node;
  `orc validate` rejects a literal that is none. `default` is the worker's
  `sandbox.firecracker.rootfs`. The worker defines the other names, see
  [configuration](configuration.md).
- When a job's image differs from its sandbox's current one, the worker switches
  it: it stops the VM without a snapshot, drops a hibernation snapshot and
  boots cold on the new image. `/home/orc` and `/var/lib/docker` (so the
  workspace) survive; changes elsewhere (`/usr`, `/etc`, packages) and
  running processes do not. The same image reuses the sandbox. Jobs of one
  workflow run that need different images wait for each other: a switch waits
  until no job runs in the sandbox, and later jobs queue behind it.
- Chats and the release job use the sandbox's current image and never switch it.
- Failures: no worker has the image: `no worker has image "X"`; the worker fixed by
  the workspace, the sandbox owner or the `worker` param lacks it: `worker E has no
  image "X"`. The workspace never moves and `default` is never substituted.
  Workers with the host driver ignore images.

## Workspace

A worker node runs in a **workspace**: one or more repositories, each either
writable on a branch or read-only. The workflow sets a default; a node may
override it. All values are templates.

```yaml
# one repository on a branch (created from `from`, else the repository base,
# when the branch does not exist yet)
workspace: { repo: "{{input.event.data.repo}}", branch: "bot/{{input.subject}}", from: main }

# several: a plain name is a read-only checkout of the base; a mapping may be
# writable on a branch
workspace:
  repos:
    - { repo: org/specs, branch: "spec/{{vars.key}}" }
    - org/api
    - { repo: org/web, mode: read-only }

# the whole list from a template
workspace:
  repos: "{{vars.repositories.map(r => r.repo)}}"
  mode: read-only
```

| Key | Meaning |
| --- | --- |
| `repo` | `org/name` of the single repository. |
| `branch` | Branch to work on (writable). |
| `from` | Starting point when the branch does not exist yet; default the manifest `base`. |
| `repos` | A list of entries, or a template producing one. |
| `mode` | `read-only` (nothing is committed) or `snapshot`. |

An entry of `repos` is a repository string (read-only at its base) or a mapping
with these keys:

| Key | Required | Meaning |
| --- | --- | --- |
| `repo` | yes | `org/name`. |
| `branch` | one of `branch`, `mode` | Writable on this branch (read-only if `mode: read-only` is also given; `mode: snapshot` with a branch is a detached snapshot of it). |
| `from` | no | Start point of a new branch. |
| `mode` | one of `branch`, `mode` | `read-only` or `snapshot`. |

Rules:

- `mode: snapshot` is read-only on a detached worktree of the local branch of
  the sandbox (at `snapshot/<org>__<repo>` of the workflow run), or of the base
  without a branch. It sees commits only: **uncommitted edits** of the
  workflow run that owns the branch are invisible. A branch the sandbox does
  not have fails the job. The snapshot is removed with the workflow run.
- A node that names repositories (`repo` or `repos`) **replaces** the
  workflow's set; other keys (such as `mode`) are merged.
- With one repository the agent works in the worktree itself; with several, in
  a directory holding each as `<org>__<repo>`. In both cases `ORC_WORKSPACE`
  names a directory with every repository as `<org>__<repo>`, for the agent
  and for `shell` commands (see [manifest](manifest.md#orc_workspace)).
- After an agent turn with a valid result, every writable repository with
  changes is committed and pushed. The rules file of each repository on a
  branch (`rules` of its [manifest](manifest.md)) goes into the prompt.
- `shell`, `git.push`, `git.tag`, `git.sync-base` and `git.rebase` work on **one**
  repository: the only writable one (or the only one). With several writable
  repositories, give such a node its own `workspace` naming one.
- A branch worktree is shared by every node of the workflow run, whatever
  workspace it appears in.

## Side chats

A **side chat** is a one-off conversation with the agent of a node ("why
did you plan it like this?"). It is not a node: the workflow does not wait for
it and never sees it unless a human sends feedback.

- **When one starts.** In the workflow run view, on an `agent` node of a
  **running** workflow run, by sending its first message. A node has one chat,
  moved to the node's newest node run on every message, and the earlier
  messages are told to the agent. It works only when the agent supports forking sessions
  (the node run's output then has `chat_session_id`) and the worker that ran it is
  connected. When the workflow run ends, its chats become read-only history.
- **What the agent sees.** A fork of the session as it was right after that
  node run (even if the workflow continued the session later), and a **read-only
  snapshot** of the workflow run's repositories at the workflow run's branches as they are on
  the worker. Nothing it changes is committed or pushed. Its first prompt says it
  is a side chat and tells it about the one tool it has,
  `send_to_workflow(text)`.
- **How feedback reaches the workflow.** The agent agrees the exact text with
  the human, waits for an explicit OK, then calls `send_to_workflow`. The CP
  raises a directed [`chat.feedback`](reference/events/chat.feedback.md) event for that
  workflow run. A workflow takes it by listing it in a `wait`:

  ```yaml
  wait-review:
    type: wait
    event:
      - { type: github.pr_merged, match: { pr: "{{vars.pr}}" } }
      - { type: chat.feedback }
    timeout: 14d
    on: { github.pr_merged: done, chat.feedback: replan, timeout: bad }
  replan:
    type: agent
    prompt: |
      A human says: {{nodes["wait-review"].data.text}}
      Revise the plan.
    on: { done: wait-review }
  ```

  If no `wait` of the workflow run accepts the event when it is sent, the tool
  returns an error to the agent (which tells the human) and nothing is stored.
  The text is `nodes["wait-review"].data.text`; `data.chat_id`, `data.node` and `data.number`
  say where it came from.

## Async nodes

An [`async`](reference/nodes/async.md) node starts work in a **child workflow run** and goes on at once through the port `started`; it never waits for the result. The child's end comes back as the event [`async.finished`](reference/events/async.finished.md), which a `wait` takes. Use it for work whose result is needed later, such as a smoke QA that runs while the review goes on.

```yaml
qa:
  type: async
  node:
    type: agent
    prompt: "Smoke-test the change for {{input.issue}}."
  on: { started: review }
# ...
wait-qa:
  type: wait
  event:
    - type: async.finished
      match: { node: qa }
      set: { qa: "{{event.data.output}}", qa_status: "{{event.data.status}}" }
  timeout: 1h
  on: { async.finished: judge, timeout: bad }
```

The full workflow, with its `orc test` file, is [examples/workflow-tests/async-qa.yaml](https://github.com/glothriel/orc/blob/master/examples/workflow-tests/async-qa.yaml).

- **Inline or a workflow.** `node:` runs one node in a read-only snapshot of the branch (nothing is committed or pushed, edits are lost with the child; see the workspace mode `snapshot` above); the child gets the parent's `input` and a copy of its `vars` and node outputs. `run:` starts a workflow with `with` as its `input`, as `map` does.
- **Finding the event.** A `wait` takes `async.finished` events of the whole workflow run: one that came before the `wait` was reached, in any earlier node, is found. `match: {node: qa}` picks one async node and `node_run` one of its node runs (an async node in a loop starts one child per node run). A consumed event is never taken twice; events of the same type are taken oldest first.
- **`status`.** `event.data.status` is the status of the child workflow run as it is: `success`, `failed`, `terminated` or `interrupted`. The `wait` leaves through the port `async.finished` for all of them; branch on `status` after it. `event.data.output` is the output of the inner node for `node:`, the output of the child for `run:`; `error` says why a child failed.
- **Keeping the result.** `set` on the `event` entry puts values of the event into `vars` when that entry's event is taken. An agent in a later node continues the session of an inline agent with `session: continue(vars.qa)`, when `vars.qa` holds its `session_id` and `worker`; in a child of an inline async node it forks the session, anywhere else it resumes it.
- **When the parent ends.** A workflow run that ends terminates its running async children; their status is `terminated`.

## A complete example

```yaml
version: 1
name: fix
trigger: { on: github.issue_label_added, match: { label: bot, author: humans } }
input: { type: object, required: [subject, event] }
vars: { round: 0 }
budgets: { fix: { max: 2 } }
defaults: { on: { failed: bad, exhausted: bad } }
workspace:
  repo: "{{input.event.data.repo}}"
  branch: "bot/issue-{{input.event.data.number}}"
output: { pr: "{{nodes.pr.url}}" }
nodes:
  develop:
    type: agent
    prompt: |
      Fix {{input.event.data.issue}}: {{input.event.data.title}}
      {{input.event.data.description}}
    on: { done: check }
  check:
    type: shell
    run: validate
    on: { pass: push, fail: fix }
  fix:
    type: agent
    session: continue(develop)
    budget: fix
    set: { round: "{{vars.round + 1}}" }
    prompt: "The checks failed (round {{vars.round + 1}}): {{nodes.check.output}}"
    on: { done: check }
  push:
    type: git.push
    on: { done: pr }
  pr:
    type: github.pr
    title: "Fix {{input.event.data.title}}"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
