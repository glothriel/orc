# Architecture

orc runs YAML-defined workflows for coding agents. This document goes top
down: what the service is made of, how an instance runs, how steps reach the
machines that do the work, how external events drive it, and the decisions
that are not obvious from the code.

## 1. The big picture

One Go binary plays two roles. The **control plane (CP)** keeps the state:
it interprets workflow definitions durably, watches GitHub and Jira, serves
the API and UI. **Edges** do the work that needs a machine: git clones and
worktrees, validation commands, and agents (Claude over ACP). An edge always
dials out to the CP, so it can run on a laptop behind NAT. `orc dev` runs a
CP and one edge in one process, connected in memory.

```mermaid
flowchart TB
  subgraph ext[Outside world]
    GH[GitHub<br/>webhooks + REST]
    JI[Jira<br/>webhooks + REST]
    HU[Humans<br/>labels, reviews, merges]
  end

  subgraph cp[Control plane: orc cp]
    HTTP[HTTP: /api, UI, /hooks, /healthz]
    EV[events<br/>pollers, webhooks, router]
    ENG[engine<br/>interprets definitions]
    DUR[durable<br/>DBOS on SQLite]
    ST[(store<br/>orc.db)]
    DSP[cp dispatcher + registry<br/>jobs, edge affinity]
    INT[integration nodes<br/>github.*, jira.comment, repos.catalog]
  end

  subgraph edge[Edge: orc edge]
    WS[workspace<br/>bare clones, worktrees]
    HD[handlers<br/>check, git, agent]
    AG[agent over ACP<br/>+ orc mcp-result]
  end

  HU --> GH & JI
  GH & JI -- events --> EV
  EV -- start / wake --> ENG
  ENG <--> DUR
  ENG --> ST
  ENG --> INT --> GH & JI
  ENG -- edge steps --> DSP
  DSP <-- gRPC stream<br/>edge dials out --> HD
  HD --> WS
  HD --> AG
  HTTP --> ST
  HTTP -- start --> ENG
```

### Packages

| Package | Role |
| --- | --- |
| `core` | domain types and every boundary (interfaces); stdlib only |
| `dsl` | loads and statically validates definitions, parses `.orc/repo.yaml` |
| `expr` | `{{ }}` templates and `script` code on goja |
| `engine` | the interpreter: visits nodes, ports, `set`, budgets, failures |
| `nodes` | node types (`agent`, `check`, `map`, `wait`, `git.*`, `github.*`, ...) |
| `durable/dbos`, `durable/memory` | durable execution (production / tests) |
| `store/sqlite`, `store/memory` | instances, node runs, maps, jobs, events |
| `events` | pollers, webhooks, snapshot diffing, routing to triggers and waits |
| `integrations/github`, `integrations/jira` | REST clients, sources, differs, fakes |
| `cp` | API, SSE, job dispatch to edges, broadcast to the UI, workspace release |
| `edge` (`handlers`, `workspace`) | job execution on the edge machine |
| `agent/acp`, `agent/result` | ACP client for the agent, `submit_result` MCP server |
| `transport/grpc`, `transport/inproc` | CP-edge protocol (`proto/orc/v1`) |
| `sys` | real clock, IDs and process execution (fakes in `sys/memory`) |

Import rules (depguard in `.golangci.yml`) keep this layered: `core` imports
nothing, pure packages (`expr`, `nodes`, `dsl`) do not touch I/O, and tests
use fakes from `*/memory` or the `fake` packages.

## 2. Workflows

A definition is one YAML file in the definitions directory, next to
`prompts/`, `schemas/`, `lib/` (JS helpers available to templates and
scripts) and `projects.yaml` (Jira project to repositories). Its hash covers
the YAML and all of these files; a running instance stays pinned to the hash
it started with.

```yaml
version: 1
name: task                   # equals the file name
trigger: { on: jira.label_added, match: { label: agent, author: humans } }
input: { type: object, required: [task] }      # JSON schema (or $ref)
vars: { round: 1 }           # instance variables, changed by `set`
budgets: { fix: { max: 2 } } # retry counters, taken by nodes with `budget`
defaults: { on: { failed: bad, exhausted: bad } }
workspace: { repo: "{{input.task.repo}}", branch: "bot/{{input.task.id}}" }
output: { pr: "{{nodes.pr.pr}}" }
nodes:
  develop: { type: agent, prompt: "Implement {{input.task.id}}", on: { done: check } }
  check:   { type: check, run: validate, on: { pass: done, fail: fix } }
  fix:     { type: agent, session: continue(develop), budget: fix, prompt: "...", on: { done: check } }
  done:    { type: end }
  bad:     { type: end, status: failed }
```

Every node leaves through a **port** (`done`, `pass`/`fail`, a verdict, an
event type, `failed`, `exhausted`, ...), and `on` maps ports to the next
node. Common node keys: `type`, `on`, `set` (templated `vars` updates),
`budget`, `workspace`.

| Type | What it does | Runs on |
| --- | --- | --- |
| `agent` | an agent turn (`role`, `prompt`, `verdicts`, `result` schema, `session: continue(X)`) | edge |
| `check` | `run: validate\|setup` from the manifest, or `cmd` | edge |
| `git.sync-base` | merge the base (or `from`) into the branch: `up-to-date`, `merged`, `conflict` | edge |
| `git.push` | commit and push the worktree | edge |
| `github.pr`, `github.comment`, `github.merge` | pull requests and idempotent comments | CP |
| `jira.comment` | idempotent Jira comment | CP |
| `repos.catalog` | repositories of a Jira project with their manifests | CP |
| `script` | JS returning `{port, vars}` | CP |
| `wait` | wait for an external event (`event`, `match`, `timeout`) | CP |
| `map` | run a child definition per item (`key`, `needs`, `group`, `concurrency`) | CP |
| `end` | end the instance (`status: failed` to fail it) | CP |

`orc validate` checks a definition statically: keys and types, unique ids,
known node types, ports, reachability, cycles (every cycle must pass a
`wait` or a budgeted node), references to `nodes.X`, compiling every
template and script, and that referenced files exist. Problems are printed
as `file:line: message`.

The expression scope is `input`, `vars`, `nodes.<id>` (each node's last
output), `event` (the last event a `wait` took), `item` inside `map`, and
`failure` (the last failure: node, port, budget, error), which workflows use
to explain an escalation and resume from the last safe node.

Every repository carries a manifest `.orc/repo.yaml` (`description`, `base`,
`validate`, `setup`, `merge`, `rules`, `interfaces`) that the `check`,
`git.*`, `github.pr` and `repos.catalog` nodes read.

### Workspaces

An edge node runs in a **workspace**: one or more repositories, each either
writable on a branch or read-only. The definition sets a default, a node
may override it, and both are templates, so the repositories can come from
data (a plan, an `item` of a `map`):

```yaml
# one repository on a branch (the instance's worktree; started from `from`,
# else the manifest base, when the branch does not exist yet)
workspace: { repo: "{{input.task.repo}}", branch: "bot/{{input.task.id}}", from: main }

# several repositories: a name is a read-only checkout of the manifest
# base, a mapping can be writable on a branch (or read-only on a branch)
workspace:
  repos:
    - { repo: PiwikPRO/specs, branch: "spec/{{vars.key}}" }
    - PiwikPRO/api
    - PiwikPRO/web

# the whole set from a template
workspace:
  repos: "{{[{repo: 'PiwikPRO/specs', branch: 'spec/' + vars.key}].concat(vars.catalog.map(r => r.repo))}}"
```

- `mode: read-only` makes every repository read-only (nothing is
  committed). Typical use: a reviewer looking at the developer's worktree.
- A node that names repositories (`repo` or `repos`) replaces the
  definition's set; other keys (`mode`) are merged.
- The agent works in the worktree itself (one repository) or in a directory
  holding every repository as `<org>__<repo>`. After a turn with a valid
  result, every writable repository with changes is committed and pushed;
  the rules files of the repositories on branches go into the prompt.
- `check`, `git.push` and `git.sync-base` work on one repository: the only
  writable one (or the only one). With several writable repositories, give
  the node its own `workspace` with one.
- A worktree on a branch is shared by every node of the instance in that
  repository, whatever workspace it appears in: an agent writing the spec
  next to read-only code and a later `git.push` of the spec repository
  see the same files.

## 3. Running an instance

The engine is a deterministic interpreter running inside one durable
workflow (`orc.RunInstance`). Every effect is a durable step, so after a
crash DBOS replays the journal and the instance continues at the node it
was in.

```mermaid
sequenceDiagram
  participant T as Trigger / API
  participant E as engine (DBOS workflow)
  participant N as node type
  participant D as dispatcher
  participant G as edge
  T->>E: start(definition hash, input)
  loop until an end node
    E->>N: Execute(node) as durable steps
    alt CP node (script, github.*, wait, map)
      N-->>E: outcome (port, output)
    else edge node (agent, check, git.*)
      N->>D: job (render step, then dispatch step)
      D->>G: job over the stream
      G-->>D: result (cached on the edge)
      D-->>N: result via durable Recv
      N-->>E: outcome
    end
    E->>E: record node run, apply set, follow on[port]
  end
  E->>E: finish: output, notify the parent map
```

- **Ports and failures.** `on` falls back to `defaults.on` for ports the
  node does not map. A `failed` or `exhausted` port (or a port a node marks
  as failed) records `failure`; a later success of the same node clears it.
  A node type error that is not a port ends the instance `failed`.
- **Budgets** (`budgets: {fix: {max: 2, reset_on: [next-task]}}`) count
  visits of the nodes that take them; the node leaves through `exhausted`
  when its budget is used up. Visiting a node listed in `reset_on` sets the
  counter back to zero.
- **`map`** expands its items into a DAG (`needs`), starts a child instance
  per item (`<instance>/<node>/<key>`) within the `concurrency` limits (one
  per `group` by default), and leaves through `done`, `failed` or `invalid`.
  Entering it again keeps finished items and only runs new or failed ones.
- **`wait`** subscribes to events and accepts those observed since the
  previous node started, so a human who reacts quickly is not missed; events
  an instance already consumed are never delivered to it twice.

## 4. Control plane and edges

```mermaid
sequenceDiagram
  participant N as edge node (CP)
  participant R as registry / dispatcher
  participant S as job store
  participant G as edge
  participant A as agent (ACP)
  N->>R: dispatch job (instance, node, visit)
  R->>S: store job, pick edge by affinity
  R->>G: Job
  G->>G: worktree for (instance, repo)
  G->>A: prompt (role + node prompt + rules)
  A->>G: submit_result via orc mcp-result
  G->>G: commit + push when the result is valid
  G->>R: Progress (transcript), Result
  R->>S: store result (first one wins)
  R-->>N: Send to the waiting instance
```

- **Affinity.** All jobs of an instance that use a repository's worktree
  on a branch go to the same edge (the worktree and agent sessions live
  there); a workspace whose branch worktrees ended up on different edges
  fails. Read-only checkouts of the base can be made on any edge. The
  affinity is stored, so it survives CP restarts; a job with no edge
  serving all its repositories waits unassigned until one connects.
- **At-least-once, idempotent.** Jobs have deterministic IDs; the edge
  caches results on disk and the CP keeps the first result. After a restart
  of either side, unfinished jobs are sent again and answered from the cache.
- **Workspaces.** Per repository, one bare clone (made on first use); per
  instance, a worktree per repository on a branch (`<instance>/<org__repo>`)
  and a detached checkout per read-only base (`<instance>/base/...`); a
  multi-repository job runs in `<instance>/views/<key>/` with a link to
  each. A job locks every worktree it uses, so two jobs never write one
  worktree at once. Changes to a clone's administration (fetch, worktree
  add/remove) are serialised per repository. When an instance ends, the CP
  sends `workspace.release` to every edge it used.
- **Which repositories.** `edge.yaml` `repos` lists what an edge serves:
  repositories or `org/*` for a whole organization.
- **Agents.** The edge starts the runner (for example `claude-agent-acp`)
  per session with file and terminal access limited to the worktree. The
  agent's only way to finish is the `submit_result` tool, served by
  `orc mcp-result`; its schema is `summary`, `verdict` (when the node has
  `verdicts`) and the node's `result` schema, with no extra fields. An
  invalid result is fixed by the agent in the same turn. `session:
  continue(X)` resumes the agent session of node X on the same edge.
- **Transport.** gRPC bidirectional stream (`proto/orc/v1/edge.proto`) with
  bearer tokens per edge, keepalives, 30 s liveness and exponential reconnect.
  `orc dev` uses the in-process transport with the same semantics.

## 5. Events

```mermaid
flowchart LR
  WH[webhook] --> Q[reconcile queue]
  PO[poller<br/>every poll_interval] --> Q
  Q --> F[fetch snapshot] --> DF[diff with the last snapshot] --> IN[(inbox)]
  IN --> RT{router}
  RT -- trigger matches --> START[start instance]
  RT -- subscription matches --> WAKE[wake a wait]
```

Webhooks only say "this entity changed"; the CP then fetches the entity and
diffs it with its last snapshot. Events therefore look the same whether they
come from a webhook or a poller, and nothing is lost when a webhook is
dropped. Events: `pr.label_added`, `pr.review_submitted`, `pr.comment_added`,
`pr.merged`, `pr.closed`, `issue.label_added`, `issue.comment_added`,
`jira.label_added`, `jira.comment_added`, ... Each has a dedupe key (comment
or review id, label and snapshot time) and an actor; `author: humans` in
`match` means "not a bot". Labels have no actor (snapshots do not say who
added them), so any label counts as human. Labels act only when added.

`github.repos` in `orc.yaml` takes repositories or `org/*`: the poller
searches each organization once (`org:X`), webhooks (one organization
webhook is enough) are accepted from every matching repository, and a
GitHub App finds its installation through the first entry (the
organization's installation for `org/*`). Nothing in the configuration has
to list the repositories a plan will touch.

GitHub authenticates with a token or a GitHub App (JWT, installation tokens
cached until shortly before expiry). Comments written by orc carry a hidden
marker (`<instance>/<node>/<visit>`) so a replayed step updates its comment
instead of posting a new one.

## 6. API and UI

`/api/` (HTTP Basic) lists instances, their state, node runs, maps and job
transcripts, and starts instances (input validated against the definition's
schema). Server-sent events push changes: `instance:<id>` for the graph and
`job:<id>` for agent transcripts (resumable with `Last-Event-ID`). The UI
(React, React Flow, ELK layout) is built by Vite into `cmd/orc/dist` and
embedded only with the `embedfront` build tag (`make build`), so plain Go
builds and tests never need Node.

## 7. Decisions worth knowing

- **DBOS fork.** DBOS on SQLite has no LISTEN/NOTIFY and upstream wakes
  `Recv` from a 1 s poller. `go.mod` replaces it with
  `github.com/glothriel/dbos-transact-golang` (branch
  `orch/local-recv-wakeup`, based on v1.10.0), where `Send` wakes local
  waiters immediately and `dbos.poll_interval` sets the poller. Drop the
  `replace` once this is upstream.
- **Pinned DBOS identity.** `ApplicationVersion` (`orc-v1`) and `ExecutorID`
  (`orc`) are fixed; the DBOS default (hash of the binary) would orphan
  running instances after every rebuild. Renaming `orc.RunInstance` has the
  same effect.
- **Step errors are data.** A step stores `{out, err}`, so a replay sees the
  same error and DBOS never retries a step on its own. A replay that diverges
  from the journal (a changed definition or node type) is
  `ErrNondeterminism`; the instance can still finish and notify its parent.
- **Templates.** One fresh goja runtime per render; `eval`, `Date.now` and
  `Math.random` throw. YAML aliases are rejected.
- **SQLite.** One `orc.db` (WAL, one connection, embedded migrations) plus
  DBOS's `dbos.db`, both in `data_dir`.
- **Config.** Secrets only by environment variable name (`*_env`); relative
  paths are relative to the config file; unknown keys are errors.
- **Deployments live outside this repository** (for example
  `../configs/<name>/`) and are checked with `orc validate --config`; orc's
  tests only use `examples/` and their own fixtures.
- **Polling bounds.** A first poll looks 2 minutes back (no backfill). Jira
  polls use a relative JQL bound, because absolute dates are interpreted in
  the Jira user's time zone.
