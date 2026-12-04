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
    WS[workspace in the instance's sandbox<br/>bare clones, worktrees]
    HD[handlers<br/>check, git, agent]
    AG[agent over ACP<br/>in a sandbox]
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
| `manifests` | central manifests read from the definitions directory |
| `events` | pollers, webhooks, snapshot diffing, routing to triggers and waits |
| `integrations/github`, `integrations/jira` | REST clients, sources, differs, fakes |
| `cp` | API, SSE, job dispatch to edges, broadcast to the UI, workspace release |
| `edge` (`handlers`, `workspace`) | job execution on the edge machine |
| `agent/acp`, `agent/result` | ACP client for the agent, `submit_result` MCP server |
| `transport/grpc`, `transport/inproc` | CP-edge protocol (`proto/orc/v1`), egress tunnel |
| `sandbox/host`, `sandbox/firecracker` | sandbox drivers: a host process, a microVM |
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
defaults: { on: { failed: bad, exhausted: bad, interrupted: bad } }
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
event type, `failed`, `exhausted`, `interrupted`, ...), and `on` maps ports
to the next node. Common node keys: `type`, `on`, `set` (templated `vars` updates),
`budget`, `workspace`.

| Type | What it does | Runs on |
| --- | --- | --- |
| `agent` | an agent turn (`role`, `prompt`, `verdicts`, `result` schema, `session: continue(X)`, `commit`: the message of the turn's commit) | edge |
| `check` | `run: validate\|setup` from the manifest, or `cmd` | edge |
| `git.sync-base` | merge the manifest base into the branch (a merge commit keeps the base in its history): `up-to-date`, `merged`, `conflict` | edge |
| `git.rebase` | the branch's own work as one commit (`message`) on top of `onto`: `up-to-date`, `rebased`, `conflict`; run it again after a conflict is resolved to continue | edge |
| `git.push` | commit and push the worktree (`force: true`: with lease, after `git.rebase`) | edge |
| `github.pr`, `github.comment`, `github.merge` | pull requests and idempotent comments | CP |
| `jira.comment` | idempotent Jira comment | CP |
| `repos.catalog` | repositories of a Jira project with their manifests | CP |
| `script` | JS returning `{port, vars}` | CP |
| `wait` | wait for one of several events (`event: [{type, match}]`, `timeout`); the port is the event's type | CP |
| `map` | run a child definition per item (`key`, `needs`, `group`, `concurrency`) | CP |
| `end` | end the instance (`status: failed` to fail it) | CP |

`orc validate` checks a definition statically: keys and types, unique ids,
known node types, ports (`interrupted` is optional on every node but
`end`), reachability, cycles (every cycle must pass a `wait` or a budgeted
node; `interrupted` edges do not count, an instance takes one once), references to `nodes.X`, compiling every
template and script, and that referenced files exist. Problems are printed
as `file:line: message`.

A definition may list the GitHub labels it uses in a top-level `labels:`
key (a list of non-empty strings). When the control plane loads the
definitions it creates the union of these labels, with a colour derived from
the name, in the `github.repos` repositories (`org/*` expands to the
organization's repositories). Existing labels are left as they are. A failure
is logged as a warning and startup continues; without a `github` section or
labels nothing is called.

The expression scope is `input`, `vars`, `nodes.<id>` (each node's last
output), `event` (the last event a `wait` took), `item` inside `map`, and
`failure` (the last failure: node, port, budget, error), which workflows use
to explain an escalation and resume from the last safe node.

A repository may carry a manifest `.orc/repo.yaml` (`description`, `base`,
`validate`, `setup`, `merge`, `rules`, `interfaces`) that the `check`,
`git.*`, `github.*` and `repos.catalog` nodes read. It is optional: a
repository without it has the empty manifest, and every field missing
from a manifest gets the same default:

- `base`: the repository's default branch (on an edge, `origin/HEAD` of
  its bare clone; on the CP, GitHub's `default_branch`);
- `description`: on the CP (`repos.catalog`), the GitHub repository's
  description; on an edge, empty;
- `validate`, `setup`, `interfaces`: none (`check run: validate` passes),
  `rules`: none, `merge`: the node's default (squash).

A manifest that exists but does not parse is an error.

The manifest may instead live in the central config, as
`<definitions_dir>/<manifests_dir>/<org>/<repo>.yaml` (`manifests_dir`
defaults to `manifests`), so the repository shows no trace of orc. It
replaces `.orc/repo.yaml` entirely (no merge). The CP reads it live (package
`manifests`, port `core.CentralManifests`) for `repos.catalog`, `github.pr`
and `github.merge`, and `cp.Dispatcher` resolves it once per job and sends
its text in `RepoRef.Manifest`; the edge parses that instead of reading the
repository. `rules` still points inside the repository. `orc validate`
checks central manifests. See docs/manifest.md.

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
  result, every writable repository with changes is committed and pushed
  (except one with a rebase stopped on a conflict: `git.rebase` continues
  it); the rules files of the repositories on branches go into the prompt.
- `check`, `git.push`, `git.sync-base` and `git.rebase` work on one repository: the only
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
  `interrupted` (below) is routed the same way but is not required: with
  no route the instance ends.
- **Budgets** (`budgets: {fix: {max: 2, reset_on: [next-task]}}`) count
  visits of the nodes that take them; the node leaves through `exhausted`
  when its budget is used up. Visiting a node listed in `reset_on` sets the
  counter back to zero.
- **`map`** expands its items into a DAG (`needs`), starts a child instance
  per item (`<instance>/<node>/<key>`) within the `concurrency` limits (one
  per `group` by default), and leaves through `done`, `failed` or `invalid`.
  Entering it again keeps finished items and only runs new or failed ones.
- **`wait`** subscribes to events and accepts those observed since a
  window start of its own node. Its first visit: since the previous node
  started, so a human who reacts quickly is not missed. A later visit of
  the same wait node: since that node's previous visit ended (with an
  event, `timeout` or `interrupted`), so an event that arrives while the
  instance works between two visits (a review posted during a long agent
  run several nodes before the wait comes back) is not missed, while one
  the previous visit did not accept is not taken. Another wait's window
  is not inherited: what came during earlier nodes is not taken by a
  wait's first visit. The end of a visit is the journaled start of the
  visit after it, so a replay computes the same windows. A visit that
  takes a pending event (below) looks at nothing new and does not move
  its node's window. Events an instance already consumed are never
  delivered to it twice, and the event that started a triggered instance
  counts as consumed from its start. Each event type has its own `match`,
  and the node leaves through the port named
  after the type it took (or `timeout`):

  ```yaml
  wait-plan-review:
    type: wait
    event:
      - { type: pr.review_submitted, match: { pr: "{{vars.plan_pr}}", author: humans } }
      - { type: pr.merged, match: { pr: "{{vars.plan_pr}}" } }
      - { type: chat.feedback }
    timeout: 14d
    on: { pr.review_submitted: verdict, pr.merged: build, chat.feedback: replan, timeout: remind }
  ```

  A wait takes one event. Others its subscription accepted meanwhile
  (several in one webhook or poll, or queued while orc was down; also one
  that came while a timed-out wait was ending) are not dropped: the wait
  reports them when it unsubscribes (journaled) and the instance keeps
  them as **pending events**. The next waits take the earliest pending
  event they accept before subscribing, however old it is; the others stay
  pending until a wait takes them or the instance ends (the API state shows
  `pending_events`). Only events delivered to a wait of the instance become
  pending: an event no wait accepted (a `resume` label added while the
  instance waited for something else) is not pending; only a later visit
  of a wait node whose window holds it (it came after that node's
  previous visit ended) can still take it. Example: a
  final pull request approved and merged in one poll; the wait takes the
  approval, a script ignores it, the wait runs again and takes the pending
  merge.

  `match` compares `author` (`humans` = not a bot, else the login),
  `subject` and `data.<key>`; a key the event does not have does not
  match; a list accepts any of its values. Its values are templates.
- **Terminate** (`orc terminate <id>`, `POST /api/instances/{id}/terminate`)
  stops a running instance for good, from the outside: its durable
  workflow is cancelled (DBOS `CancelWorkflow`, plus interrupting the
  execution in this process), so it neither continues nor resumes after a
  restart. Then the running children of its `map` nodes are terminated
  and their items record the children's ends (the cancelled workflow no
  longer receives them; a terminated child is a failed item), every visit in progress is closed (its job gets an error result, so it
  is not sent again and a late result is ignored, and the edge is told to
  stop it; its wait subscription is removed; the node run ends
  `terminated`), and the instance ends with status `terminated` through
  the same path as any end: workspaces released on the edges, the parent
  notified (a terminated child is a failed item of its map). An ended
  instance answers 409; repeating a terminate that was cut short
  completes it.
- **Interrupt** (`orc interrupt <id>`, `POST /api/instances/{id}/interrupt`,
  same codes) stops a running instance gracefully. The API sends a
  durable message to its workflow (topic `interrupt`, it survives a
  restart). The engine takes it after every node visit and before a node
  waits (every `Recv` of a node type first takes a pending interrupt and
  then does not wait: `ErrInterrupted`); the visit in progress then leaves
  through the port `interrupted`. Nodes that do not wait (`script`,
  `jira.comment`, `github.*`, ...) finish their work first. A node already
  waiting is cut short by the API: its job is cancelled like on terminate
  (`agent`, `check`, `git.*`: the cancellation is delivered as the job's
  result), its subscription is cancelled (`wait`: the cancellation is
  sent on its topic; pending events are kept), and the running children
  are interrupted, each through its own route, while the `map` starts no
  more items and waits for them all. The interrupted route is an ordinary
  workflow (any node, no timeout; terminate still works); whatever end it
  reaches, the instance ends `interrupted`, a failed item for its parent's
  map. Once taken (`state.interrupted`), another interrupt does nothing
  (200); before that it is sent and cut short again, which is harmless.
  An instance that ends by itself before taking it keeps its status.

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
  A->>G: submit_result (MCP, the sandbox's orc service)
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
- **Workspaces.** An instance's workspace lives in its sandbox (§8):
  everything the edge does there (git, setup and check commands, reading
  manifests and rules, writing `.orc/conflicts.md`) is a command through
  the sandbox's `Exec`, with a grant of the job (read-only git, or push to
  the workspace's branches for `git.push` and the agent's commit). In the
  sandbox's work directory: per repository one bare clone in `repos/`
  (made on first use from `git_url`, by default
  `https://github.com/{repo}.git` through the sandbox's git service;
  recording the remote's default branch as `origin/HEAD`); in `work/`, a
  worktree per repository on a branch (`<org__repo>`) and a detached
  checkout per read-only base (`base/...`); a multi-repository job runs
  in `views/<key>/` with a link to each. A job locks every worktree it
  uses, so two jobs never write one worktree at once; changes to a
  clone's administration (fetch, worktree add) are serialised per
  repository. When an instance ends, the CP sends `workspace.release` to
  every edge it used, which destroys the sandbox and with it the
  workspace. The edge itself holds no git credentials.
- **Which repositories.** `edge.yaml` `repos` lists what an edge serves:
  repositories or `org/*` for a whole organization.
- **Agents.** The edge starts the runner (for example `claude-agent-acp`)
  per session in its instance's sandbox (§8) through `Sandbox.Exec`; ACP runs over that command's stdin and stdout. The edge
  offers the agent no client file system or terminal: the agent works
  with its own tools inside the sandbox, which is the boundary. The
  agent's only way to finish is the `submit_result` tool of the edge's
  own MCP server (streamable HTTP), the sandbox's `orc` service: the
  agent gets it as an ACP `McpServerHttp` with the job's grant token as
  bearer, which says which job's tools it reaches (runners must support
  `mcpCapabilities.http`); its schema is `summary`, `verdict` (when the node has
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
`pr.merged`, `pr.closed`, `pr.ci_failed`, `pr.ci_passed`, `issue.label_added`,
`issue.comment_added`, `jira.label_added`, `jira.comment_added`, ... Each has
a dedupe key (comment or review id, label, head commit and snapshot time) and
an actor; `author: humans` in `match` means "not a bot". The actor is a bot
when the account is (`bot_login`, `bot_account_id`, GitHub type Bot) and on
every comment carrying orc's marker (below), so orc's own comments never
wake a wait for humans even when orc posts with a person's token. Labels
have no actor (snapshots do not say who added them), so any label counts as
human. Labels act only when added.

Events raised inside orc for one instance are **directed**: `Event.Instance`
names the instance, only its waits can receive the event, and it starts no
instance through a trigger. `chat.feedback` (section 7) is one.

`github.repos` in `orc.yaml` takes repositories or `org/*`: the poller
searches each organization once (`org:X`), webhooks (one organization
webhook is enough) are accepted from every matching repository, and a
GitHub App finds its installation through the first entry (the
organization's installation for `org/*`). Nothing in the configuration has
to list the repositories a plan will touch.

CI is the GitHub Actions workflow runs of a pull request's head commit,
the latest run of each workflow. Its state is `none` (no runs), `pending`
(a run not completed), `failure` (a run failed, timed out or failed to
start) or `success`; cancelled, skipped and neutral runs are not failures,
and a failure is reported only once every run has finished. `pr.ci_failed`
and `pr.ci_passed` are raised when the state turns to failure or success,
or is failure or success for a new head commit; the first read is a
baseline. Their actor is a bot; data: `repo`, `number`, `pr`, `sha`, and
for `pr.ci_failed` `failed: [{workflow, conclusion, url}]`. A run does not
update its pull request, so the poller also lists the Actions runs of every
configured repository with an open pull request (found by one `is:pr
is:open` search over all scopes), created since the cursor minus 6 hours and
updated since the cursor, and maps them to pull requests through the run's
`pull_requests` or, when empty (forks), `commits/{sha}/pulls`; webhooks
accept `workflow_run`. For `org/*` on a large organization this costs one
runs request per repository with an open pull request per pass, and the
search returns at most 1000 results: webhooks are preferable there.

GitHub authenticates with a token or a GitHub App (JWT, installation tokens
cached until shortly before expiry). Comments written by orc carry a marker
(`<instance>/<node>/<visit>`, `core.VisitID`, also the ID of the visit's
job and subscription) in the body, so a replayed step updates its
comment instead of posting a new one: a hidden `<!-- orc:... -->` tag on
GitHub, a last paragraph "orc" linking to `https://orc.invalid/<marker>`
on Jira (left out of the comment text). The sources record it in the
snapshot to tell orc's comments from the person's whose account orc may
use.

## 6. API and UI

`/api/` (HTTP Basic) lists instances, their state, node runs, maps and job
transcripts, starts instances (input validated against the definition's
schema), terminates and interrupts them. Server-sent events push changes: `instance:<id>` for the graph and
`job:<id>` for agent transcripts (resumable with `Last-Event-ID`).

| Endpoint | What |
| --- | --- |
| `POST /api/instances` | start an instance `{definition, input, subject}` |
| `GET /api/instances[?status=&definition=&parent=]`, `GET /api/instances/{id}` | instances, one with state, node runs, maps, definition |
| `POST /api/instances/{id}/terminate` | stop a running instance for good (section 3); the instance, 409 when it already ended |
| `POST /api/instances/{id}/interrupt` | stop a running instance through its `interrupted` route (section 3); the instance, 409 when it already ended |
| `GET /api/instances/{id}/stream` | SSE: `node_run`, `state`, `map`, `instance`, `chat` |
| `GET /api/jobs/{id}/events`, `GET /api/jobs/{id}/stream` | a job's transcript (SSE `job_event`) |
| `GET /api/edges` | edges, connected or not |
| `POST /api/instances/{id}/chats` `{node, visit}` | open a side chat on an agent run |
| `GET /api/instances/{id}/chats`, `GET /api/chats` | chats of an instance, all chats (newest change first) |
| `GET /api/chats/{id}` | a chat with its turns, `edge_connected`, `accepts_feedback` |
| `POST /api/chats/{id}/messages` `{text}` | next message: `{job_id}` of the turn (409 while answering or with the edge offline) |
| `GET /api/chats/stream`, `GET /api/chats/{id}/stream` | SSE `chat` on every chat change |

The UI
(React, React Flow, ELK layout) is built by Vite into `cmd/orc/dist` and
embedded only with the `embedfront` build tag (`make build`), so plain Go
builds and tests never need Node.

## 7. Side chats

A side chat is a one-off conversation with the agent of one node run ("why
did you plan it like this?"), next to the workflow, not a node of it. Chats
are only on running instances: they need the run's workspace and the
agent's sessions, which go with the instance. When it ends, its chats are
history (readable, no new messages; the CP refuses them).

```mermaid
sequenceDiagram
  participant U as Human (UI)
  participant C as CP (chats)
  participant E as edge
  participant A as agent (fork)
  participant W as waiting instance
  Note over E: after every agent run: session/fork, id = chat_session_id
  U->>C: open chat on plan#2, then a message
  C->>E: agent.chat job (not durable)
  E->>E: read-only snapshot of the run's branches
  E->>A: first turn: fork chat_session_id, prompt
  A-->>U: answer (job events, transcript)
  U->>A: "OK, send it"
  A->>E: send_to_workflow(text)
  E->>C: Feedback
  C->>W: chat.feedback (inbox, router), if a wait takes it
  C-->>A: sent / refused
```

- **Snapshot per run.** Right after every agent turn the edge forks the
  session (`session/fork`, an unstable ACP method; no prompt) and the node
  output carries the copy as `chat_session_id`. A chat forks that copy, so
  it sees exactly the run it was opened on, even after the workflow
  continued the session, and the workflow never sees the chat. Agents
  without `sessionCapabilities.fork` leave no `chat_session_id`: no chat.
- **Turns** are `agent.chat` jobs (`chat/<chat>/<n>`) sent straight to the
  edge of the run (the agent's transcripts live there): not durable, not in
  the job store; a disconnected edge fails the message at once (409), and a
  turn running when its edge disconnects or the CP restarts ends as an
  error (send it again). The
  first turn forks, later turns load the chat's own session. The edge emits
  the user's message as the first job event, so the job transcript shows
  both sides. Chats and their turns are stored in `chats` (SQLite).
- **Files.** The chat works in `<instance>/chats/<chat>/`: a detached
  checkout of every repository of the run at the instance's branch as it
  is on the edge (pushed or not; the base for a repository without a
  branch), made once per chat, taking no lock of the instance's worktrees,
  never committed. The release of the instance removes it.
- **Feedback.** The chat agent has one MCP tool, `send_to_workflow(text)`;
  its description makes the agent agree on the exact text with the human
  and get an explicit OK before calling it (there is no button). The CP
  turns it into a directed event `chat.feedback` for the chat's instance
  (`data`: `text`, `chat_id`, `node`, `visit`; actor: the human who opened
  the chat; dedupe key per chat turn) and routes it like any event. A
  workflow takes it by listing it in a `wait`
  (`- { type: chat.feedback }`, with its own `match` if any). When no wait
  of the instance takes it, the tool returns an error and nothing is
  stored; the chat shows `accepts_feedback` either way.

## 8. Sandboxes and egress

Sandboxed work (the goal: an agent with its tools, Docker included)
holds no credentials. It reaches named **services** (`anthropic`,
`openai`, `git`, ...) at `127.0.0.1:<port>` inside the sandbox; the
edge serves them and sends every request through the **egress tunnel**
to the CP, which adds its own credentials.

```
sandbox ── 127.0.0.1:port ──▶ driver (vsock / loopback) ──▶ edge gateway
                                         sandbox token checked, dropped
edge ── gRPC EgressService.Forward (edge bearer token) ──▶ CP egress
CP: upstream per service (orc.yaml egress) ──▶ api.anthropic.com, github.com, ...
```

- **Drivers** (`core.SandboxDriver`) are interchangeable: `host` (a
  process of the edge's user, services on the host's loopback: the
  local mode, no isolation) and `firecracker` (a microVM per sandbox in a
  runner container; the host reaches it only over vsock, `orc-guest`
  inside forwards the service ports and runs commands). A driver moves
  connections and runs commands; it knows nothing of HTTP or tokens.
- **Services are a decorator.** `edge.ServiceDriver`
  (`core.ServiceSandboxes`) wraps any driver: the sandboxes it creates
  serve the egress services (tunnelled to the CP) and the edge's own
  (`orc`: the MCP server of the result collector), one gateway server per
  service; they are `core.Sandbox` like any other, and nothing reaches
  into a sandbox but through that interface.
- **Sandbox per instance.** `edge.InstanceSandboxes` creates an
  instance's sandbox on its first agent or chat job; its jobs share it,
  each with a grant of its own, and `workspace.release` (the instance's
  end) destroys it. At start the edge sweeps its driver: sandboxes left
  by an earlier process are destroyed (`host`: their directories;
  `firecracker`: containers, disks, sockets) and their instances get new
  ones. A release the edge missed (it was offline) leaves the sandbox
  until the edge restarts.
- **Isolation is the driver's.** `host` has none on purpose (its
  commands run as the edge's user, with its environment: a `file://`
  `git_url` or the user's git credentials still work there); a local
  driver confining commands to their sandbox's directory (bubblewrap or
  Landlock) is planned. The workspace lives inside the sandbox, so the
  interface needs no host mounts.
- **Grants.** A sandbox's services take only the tokens it granted
  (`Grant(access)`, until `Revoke`): a random token per job's commands,
  carrying the job it is for. The grant's `Env` holds the services'
  addresses (`ORC_SERVICE_<NAME>`) and the variables their clients read
  with the token (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, basic auth in
  git's `insteadOf` for `https://github.com/`); the caller passes it to
  the commands it means. The gateway answers 401 otherwise, so local
  processes cannot use the CP's credentials (with `firecracker` the
  gateway listens only on sockets in a private directory anyway), and a
  job's token never reaches another job's tools.
- **Access travels with each request.** A grant's access (its job and
  the branches it may push to) goes with every egress request through
  the tunnel; the edge vouches for it, sandbox tokens never reach the CP.
- **Upstreams** (`cp.Upstream`): `http` sets one credential header
  (API key or bearer token); `git` allows only smart HTTP of the allowed
  repositories (`github.repos` by default) with the github section's
  token (PAT or App installation token) as basic auth. Fetching needs
  nothing more. A push (`git-receive-pack`, and its `info/refs`) needs an
  access that may push to the repository; the CP reads the ref update
  commands at the start of the body and refuses the whole push unless
  every ref is a branch both of the access and of the CP's
  `push_branches` (names or `prefix/*`; none: no pushes, whatever an edge
  asks). Agents' and chats' grants are read only.
- **Tunnel.** One gRPC stream per HTTP exchange, bodies in chunks both
  ways (git packs, streamed model answers). The egress client has its
  own connection, so `orc sandbox run` needs no edge registration.
- Not yet: snapshots of a ready VM, egress allowlists for the VM's own
  network (it has NAT for `docker pull`), scoping a grant's services (a
  check's grant also reaches the model APIs). An edge restart sweeps the
  sandboxes and with them the workspaces: the next job of the instance
  clones again from the remote (what was pushed survives; agent sessions
  inside the sandbox do not, so `continue` loses affinity).

## 9. Decisions worth knowing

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
