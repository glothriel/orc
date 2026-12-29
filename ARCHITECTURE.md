# Architecture

orc runs YAML-defined workflows for coding agents. This document goes top
down: what the service is made of, how a workflow run runs, how jobs reach the
machines that do the work, how external events drive it, and the decisions
that are not obvious from the code.

## 1. The big picture

One Go binary plays two roles. The **control plane (CP)** keeps the state:
it interprets workflows durably, watches GitHub, Jira, Slack and Discord, serves
the API and UI. **Workers** do the work that needs a machine: git clones and
worktrees, validation commands, and agents (Claude over ACP). A worker always
dials out to the CP, so it can run on a laptop behind NAT. `orc dev` runs a
CP and one worker in one process, connected in memory.

```mermaid
flowchart TB
  subgraph ext[Outside world]
    GH[GitHub<br/>webhooks + REST]
    JI[Jira<br/>webhooks + REST]
    SL[Slack<br/>webhooks + Web API]
    DC[Discord<br/>Gateway + REST]
    HU[Humans<br/>labels, reviews, merges]
  end

  subgraph cp[Control plane: orc cp]
    HTTP[HTTP: /api, UI, /hooks, /healthz]
    EV[events<br/>pollers, webhooks, router]
    ENG[engine<br/>interprets workflows]
    DUR[durable<br/>DBOS on SQLite]
    ST[(store<br/>orc.db)]
    DSP[cp dispatcher + registry<br/>jobs, worker affinity]
    INT[integration nodes<br/>github.* (pr, comment, labels, merge, workflow_dispatch, workflow_run_logs), jira.* (comment, labels, fields, issue, search), slack.reply, slack.create_thread, slack.react, discord.reply, discord.create_thread, discord.react]
  end

  subgraph worker[Worker: orc worker]
    WS[workspace in the workflow run's sandbox<br/>bare clones, worktrees]
    HD[handlers<br/>shell, git, agent]
    AG[agent over ACP<br/>in a sandbox]
  end

  HU --> GH & JI
  GH & JI -- events --> EV
  EV -- start / wake --> ENG
  ENG <--> DUR
  ENG --> ST
  ENG --> INT --> GH & JI & SL & DC
  ENG -- worker jobs --> DSP
  DSP <-- gRPC stream<br/>worker dials out --> HD
  HD --> WS
  HD --> AG
  HTTP --> ST
  HTTP -- start --> ENG
```

### Packages

| Package | Role |
| --- | --- |
| `core` | domain types and every boundary (interfaces); stdlib only |
| `dsl` | loads and statically validates workflows, parses `.orc/repo.yaml` |
| `wftest`, `wftest/js` | workflow tests: fakes, fake clock and a session on the real engine; the JavaScript runtime of `orc test` |
| `expr` | `{{ }}` templates and `script` code on goja |
| `engine` | the interpreter: runs nodes, ports, `set`, budgets, failures |
| `nodes` | node types (`agent`, `shell`, `map`, `wait`, `git.*`, `github.*`, ...) |
| `durable/dbos`, `durable/memory` | durable execution (production / tests) |
| `store/sqlite`, `store/memory` | workflow runs, node runs, maps, jobs, events |
| `manifests` | central manifests read from the workflows directory |
| `events` | pollers, webhooks, snapshot diffing, routing to triggers and waits, the cron scheduler |
| `integrations/github`, `integrations/jira`, `integrations/slack`, `integrations/discord` | REST clients, sources, differs, fakes |
| `cp` | API, SSE, job dispatch to workers, broadcast to the UI, workspace release |
| `worker` (`handlers`, `workspace`) | job execution on the worker machine |
| `agent/acp`, `agent/result` | ACP client for the agent, `submit_result` MCP server |
| plugin tools | `github.workflow-run-logs`, `jira.read` and `jira.write` live in their plugin package and reach the plugin's proxy (`github/actions`, `jira`) through the tunnel |
| `scriptplugin` | script plugins: loads `<name>.js` and `<name>.worker.js` of `plugins_dir` (goja) into `plugin.Plugin`s at control plane start, and serves and loads the worker bundles |
| `transport/grpc`, `transport/inproc` | CP-worker protocol (`proto/orc/v1`), egress tunnel |
| `sandbox/host`, `sandbox/firecracker` | sandbox drivers: a host process, a microVM |
| `retry` | shared retry policy of the control plane's egress and the worker's network git operations; imports only `core` |
| `sys` | real clock, IDs and process execution (fakes in `sys/memory`) |

Import rules (depguard in `.golangci.yml`) keep this layered: `core` imports
nothing, pure packages (`expr`, `nodes`, `dsl`) do not touch I/O, and tests
use fakes from `*/memory` or the `fake` packages.

## 2. Workflows

A workflow is one YAML file in the workflows directory, next to
`prompts/`, `schemas/` and `lib/`. Its hash covers the YAML
and all of these files; a running workflow run stays pinned to the hash it
started with.

The reference lives in the docs, not here:

- [docs/workflows.md](docs/workflows.md): top-level keys, ports, `set`,
  budgets, workspaces, expressions and what runs on the CP or a worker.
- [docs/reference/nodes/](docs/reference/nodes/README.md): one page per node type.
- [the event reference](docs/reference/events/README.md): event types, payloads and `match`.
- [docs/manifest.md](docs/manifest.md): the `.orc/repo.yaml` manifest.

What matters for the design:

- Every node leaves through a **port**, and `on` maps ports to the next node.
  Nodes of the `agent`, `shell` and `git.*` types run on a worker; `github.*`,
  `jira.*`, `slack.reply`, `slack.create_thread`, `slack.react`, `discord.reply`, `discord.create_thread`, `discord.react`, `script`, `wait`, `map` and `end` run on
  the CP.
- `orc validate` checks a workflow statically (keys, ids, ports,
  reachability, cycles through a `wait` or a budgeted node, `nodes.X`
  references, compiling every template and script, referenced files).
  Problems are printed as `file:line: message`.
- The expression scope is `input`, `vars`, `nodes.<id>`, `item`
  and `failure`; the last one lets workflows explain an escalation and
  resume from the last safe node.
- A workflow may list the GitHub labels it uses in a top-level `labels:`
  key (a list of non-empty strings). When the control plane loads the
  workflows it creates the union of these labels, with a colour derived
  from the name, in the `plugins.github.repos` repositories (`org/*` expands to the
  organization's repositories). Existing labels are left as they are; a
  failure is logged as a warning and startup continues.
- A repository's manifest is optional: a repository without it has the empty
  manifest, and a manifest that exists but does not parse is an error. It may
  instead live in the central config, as
  `<workflows_dir>/<manifests_dir>/<org>/<repo>.yaml`, and then replaces
  `.orc/repo.yaml` entirely. The CP reads it live (package `manifests`, port
  `core.CentralManifests`) for `github.pr` and `github.merge`,
  and `cp.Dispatcher` resolves it once per job and sends its text in
  `RepoRef.Manifest`; the worker parses that instead of reading the repository.
  `rules` still points inside the repository.

### Workspaces

A worker node runs in a **workspace**: one or more repositories, each either
writable on a branch or read-only (syntax in
[docs/workflows.md](docs/workflows.md)). Internals:

- The agent works in the worktree itself (one repository) or in a directory
  holding every repository as `<org>__<repo>`. After a turn with a valid
  result, every writable repository with changes is committed and pushed
  (except one with a rebase stopped on a conflict: `git.rebase` continues
  it); the rules files of the repositories on branches go into the prompt.
- A worktree on a branch is shared by every node of the workflow run in that
  repository, whatever workspace it appears in: an agent writing the spec
  next to read-only code and a later `git.push` of the spec repository
  see the same files.

## 3. Running a workflow run

The engine is a deterministic interpreter running inside one durable
workflow (`orc.RunWorkflowRun`). Every effect is journaled by DBOS, so after a
crash DBOS replays the journal and the workflow run continues at the node it
was in.

```mermaid
sequenceDiagram
  participant T as Trigger / API
  participant E as engine (DBOS workflow)
  participant N as node type
  participant D as dispatcher
  participant G as worker
  T->>E: start(workflow hash, input)
  loop until an end node
    E->>N: Execute(node) as a node run
    alt CP node (script, github.*, wait, map)
      N-->>E: outcome (port, output)
    else worker node (agent, shell, git.*)
      N->>D: job (render, then dispatch)
      D->>G: job over the stream
      G-->>D: result (cached on the worker)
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
  A node type error that is not a port ends the workflow run `failed`.
  `interrupted` (below) is routed the same way but is not required: with
  no route the workflow run ends.
- **Budgets** (`budgets: {fix: {max: 2, reset_on: [next-task]}}`) count
  node runs of the nodes that take them; the node leaves through `exhausted`
  when its budget is used up. Running a node listed in `reset_on` sets the
  counter back to zero.
- **`map`** expands its items into a DAG (`needs`), starts a child workflow run
  per item (`<workflow run>/<node>/<key>`) within the `concurrency` limits (one
  per `group` by default), and leaves through `done`, `failed` or `invalid`.
  Entering it again keeps finished items and only runs new or failed ones.
- **`wait`** subscribes to events and accepts those observed since a
  window start of its own node. Its first node run: since the previous node
  started, so a human who reacts quickly is not missed. A later node run of
  the same wait node: since that node's previous node run ended (with an
  event, `timeout` or `interrupted`), so an event that arrives while the
  workflow run works between two node runs (a review posted during a long agent
  run several nodes before the wait comes back) is not missed, while one
  the previous node run did not accept is not taken. Another wait's window
  is not inherited: what came during earlier nodes is not taken by a
  wait's first node run. The end of a node run is the journaled start of the
  node run after it, so a replay computes the same windows. A node run that
  takes a pending event (below) looks at nothing new and does not move
  its node's window. Events a workflow run already consumed are never
  delivered to it twice, and the event that started a triggered workflow run
  counts as consumed from its start. Each event type has its own `match`,
  and the node leaves through the port named
  after the type it took (or `timeout`):

  ```yaml
  wait-plan-review:
    type: wait
    event:
      - { type: github.pr_review_submitted, match: { pr: "{{vars.plan_pr}}", author: humans } }
      - { type: github.pr_merged, match: { pr: "{{vars.plan_pr}}" } }
      - { type: chat.feedback }
    timeout: 14d
    on: { github.pr_review_submitted: verdict, github.pr_merged: build, chat.feedback: replan, timeout: remind }
  ```

  A wait takes one event. Others its subscription accepted meanwhile
  (several in one webhook or poll, or queued while orc was down; also one
  that came while a timed-out wait was ending) are not dropped: the wait
  reports them when it unsubscribes (journaled) and the workflow run keeps
  them as **pending events**. The next waits take the earliest pending
  event they accept before subscribing, however old it is; the others stay
  pending until a wait takes them or the workflow run ends (the API state shows
  `pending_events`). Only events delivered to a wait of the workflow run become
  pending: an event no wait accepted (a `resume` label added while the
  workflow run waited for something else) is not pending; only a later node run
  of a wait node whose window holds it (it came after that node's
  previous node run ended) can still take it. Example: a
  final pull request approved and merged in one poll; the wait takes the
  approval, a script ignores it, the wait runs again and takes the pending
  merge.

  `match` compares `author` (`humans` = not a bot, else the login),
  `subject` and `data.<key>`; a key the event does not have does not
  match; a list accepts any of its values. Its values are templates.
- **Terminate** (`orc terminate <id>`, `POST /api/workflow-runs/{id}/terminate`)
  stops a running workflow run for good, from the outside: its durable
  workflow is cancelled (DBOS `CancelWorkflow`, plus interrupting the
  execution in this process), so it neither continues nor resumes after a
  restart. Then the running children of its `map` nodes are terminated
  and their items record the children's ends (the cancelled workflow no
  longer receives them; a terminated child is a failed item), every node run in progress is closed (its job gets an error result, so it
  is not sent again and a late result is ignored, and the worker is told to
  stop it; its wait subscription is removed; the node run ends
  `terminated`), and the workflow run ends with status `terminated` through
  the same path as any end: workspaces released on the workers, the parent
  notified (a terminated child is a failed item of its map). An ended
  workflow run answers 409; repeating a terminate that was cut short
  completes it.
- **Interrupt** (`orc interrupt <id>`, `POST /api/workflow-runs/{id}/interrupt`,
  same codes) stops a running workflow run gracefully. The API sends a
  durable message to its workflow (topic `interrupt`, it survives a
  restart). The engine takes it after every node run and before a node
  waits (every `Recv` of a node type first takes a pending interrupt and
  then does not wait: `ErrInterrupted`); the node run in progress then leaves
  through the port `interrupted`. Nodes that do not wait (`script`,
  `jira.comment`, `github.*`, ...) finish their work first. A node already
  waiting is cut short by the API: its job is cancelled like on terminate
  (`agent`, `shell`, `git.*`: the cancellation is delivered as the job's
  result), its subscription is cancelled (`wait`: the cancellation is
  sent on its topic; pending events are kept), and the running children
  are interrupted, each through its own route, while the `map` starts no
  more items and waits for them all. The interrupted route is an ordinary
  workflow (any node, no timeout; terminate still works); whatever end it
  reaches, the workflow run ends `interrupted`, a failed item for its parent's
  map. Once taken (`state.interrupted`), another interrupt does nothing
  (200); before that it is sent and cut short again, which is harmless.
  A workflow run that ends by itself before taking it keeps its status.

## 4. Control plane and workers

```mermaid
sequenceDiagram
  participant N as worker node (CP)
  participant R as registry / dispatcher
  participant S as job store
  participant G as worker
  participant A as agent (ACP)
  N->>R: dispatch job (workflow run, node, node run)
  R->>S: store job, pick worker by affinity
  R->>G: Job
  G->>G: worktree for (workflow run, repo)
  G->>A: prompt (role + node prompt + rules)
  A->>G: submit_result (MCP, the tool server)
  G->>G: commit + push when the result is valid
  G->>R: Progress (transcript), Result
  R->>S: store result (first one wins)
  R-->>N: Send to the waiting workflow run
```

- **Affinity.** All jobs of a workflow run that use a repository's worktree
  on a branch go to the same worker (the worktree and agent sessions live
  there); a workspace whose branch worktrees ended up on different workers
  fails. Read-only checkouts of the base can be made on any worker. The
  affinity is stored, so it survives CP restarts; a job with no worker
  serving all its repositories waits unassigned until one connects.
- **At-least-once, idempotent.** Jobs have deterministic IDs; the worker
  caches results on disk and the CP keeps the first result. After a restart
  of either side, unfinished jobs are sent again and answered from the cache.
- **Workspaces.** A workflow run's workspace lives in its sandbox (§8):
  everything the worker does there (git, setup and check commands, reading
  manifests and rules, writing `.orc/conflicts.md`) is a command through
  the sandbox's `Exec`, with a grant of the job (read-only git, or push to
  the workspace's branches for `git.push` and the agent's commit). In the
  sandbox's work directory: per repository one bare clone in `repos/`
  (made on first use from `git_url`, by default
  `https://github.com/{repo}.git` through the sandbox's `github` proxy;
  recording the remote's default branch as `origin/HEAD`); in `work/<run>/` (`<run>` the first 12 hex digits of the SHA-256 of
  the workflow run ID, so runs in one sandbox never collide), a
  worktree per repository on a branch (`<org__repo>`) and a detached
  checkout per read-only base (`base/...`); a multi-repository job runs
  in `views/<key>/` with a link to each. A job locks every worktree it
  uses, so two jobs never write one worktree at once; changes to a
  clone's administration (fetch, worktree add) are serialised per
  repository. When a workflow run ends, the CP sends `workspace.release` to
  every worker it used; the worker removes the workflow run's workspace and,
  if the run is its own sandbox owner, destroys the sandbox. A child that
  shares its owner's sandbox (`sandbox: parent` on `map`) removes only its
  `work/<run>/` and prunes the clones' worktree metadata. The worker itself holds no git credentials.
- **Which repositories.** `worker.yaml` `repos` lists what a worker serves:
  repositories or `org/*` for a whole organization.
- **Agents.** The worker starts the agent (for example `claude-agent-acp`)
  per session in its workflow run's sandbox (§8) through `Sandbox.Exec`; ACP runs over that command's stdin and stdout. The worker
  offers the agent no client file system or terminal: the agent works
  with its own tools inside the sandbox, which is the boundary. The
  agent's only way to finish is the `submit_result` tool of the tool server
  (the sandbox's `orc` MCP server, streamable HTTP): the
  agent gets it as an ACP `McpServerHttp` with the job's grant token as
  bearer, which says which job's tools it reaches (agents must support
  `mcpTools.http`); its schema is `summary`, `verdict` (when the node has
  `verdicts`) and the node's `result` schema, with no extra fields. An
  invalid result is fixed by the agent in the same turn. `session:
  continue(X)` resumes the agent session of node X on the same worker.
- **Transport.** gRPC bidirectional stream (`proto/orc/v1/worker.proto`) with
  bearer tokens per worker, keepalives, 30 s liveness and exponential reconnect.
  `orc dev` uses the in-process transport with the same semantics.

### Script plugins

`cmd/orc` loads the script plugins of `plugins_dir` (`internal/scriptplugin`) once at start, checks their names against the bundled plugins and registers them like any plugin. The control plane file contributes sources, differs, node types, proxies and event types. The worker file never runs on the control plane: a worker that has `plugins.<name>` in worker.yaml for a name that is not bundled calls `WorkerService.PluginBundles` before it registers, with the hash of each bundle it holds. The control plane answers with the files that differ (`scriptplugin.Bundles`), and the worker (`scriptplugin.WorkerSet`) loads them, decodes its config against the schema, and announces the plugin's proxies in `Register`. Tools reach their proxies only through the egress tunnel.

## 5. Events

```mermaid
flowchart LR
  WH[webhook] --> Q[reconcile queue]
  PO[poller<br/>every poll_interval] --> Q
  LI[plugin listener<br/>Contribution.Listen] --> Q
  Q --> F[fetch snapshot] --> DF[diff with the last snapshot] --> IN[(inbox)]
  IN --> RT{router}
  RT -- interrupt matches --> INT[interrupt workflow run]
  RT -- trigger matches --> START[start workflow run]
  RT -- subscription matches --> WAKE[wake a wait]
  SC[scheduler<br/>trigger.cron] -- each fire --> START
```

A trigger starts a workflow run in a second way: the scheduler (`events.Scheduler`)
runs one goroutine per workflow with `trigger.cron`, sleeps until the next
fire of its schedule in the workflow's timezone and starts a workflow run
through the same starter, with subject `cron:<workflow>` and a deterministic
id per workflow and scheduled time, so several control plane instances start
one workflow run per fire. A fire while a workflow run for that subject is
active is skipped. The schedule is read from the workflows loaded at start
(like `trigger.on`), fires missed while the control plane was down are not
replayed, and a cron fire is not a recorded event.

A plugin whose vendor pushes over a long-lived connection instead of a webhook
contributes `Listen`: the control plane runs it in the background until it
stops and gives it a callback that enqueues entity references into the same
queue; the registry drops references of another source than the plugin, and a
returned error is logged.

Webhooks only say "this entity changed"; the CP then fetches the entity and
diffs it with its last snapshot. Events therefore look the same whether they
come from a webhook or a poller, and nothing is lost when a webhook is
dropped. The event types and payloads are in [the event reference](docs/reference/events/README.md).
Each has a dedupe key (comment or review id, label, head commit and snapshot time) and
an actor; `author: humans` in `match` means "not a bot". The actor is a bot
when the account is (`bot_login`, `bot_account_id`, GitHub type Bot) and on
every comment carrying orc's marker (below), so orc's own comments never
wake a wait for humans even when orc posts with a person's token. Labels
have no actor (snapshots do not say who added them), so any label counts as
human. Labels act only when added.

The router has a third job next to subscriptions and triggers: a workflow's
`interrupt.event` lists events that interrupt its running workflow runs of the
event's subject. It does so first, through `Engine.Interrupt` (the path of
`POST /api/workflow-runs/{id}/interrupt`) with the event as the cause, and
skips the subscriptions of the workflow runs it interrupted, so the interrupt
wins over a `wait`. An engine error fails routing and the event is routed again
(`RouteUnrouted`); an ended workflow run is skipped.

Events raised inside orc for one workflow run are **directed**: `Event.WorkflowRun`
names the workflow run, only its waits can receive the event, and it starts no
workflow run through a trigger. `chat.feedback` (section 7) is one.

`plugins.github.repos` in `orc.yaml` takes repositories or `org/*`: the poller
searches each organization once (`org:X`), webhooks (one organization
webhook is enough) are accepted from every matching repository, and a
GitHub App finds its installation through the first entry (the
organization's installation for `org/*`). Nothing in the configuration has
to list the repositories a plan will touch.

CI is the GitHub workflow runs of a pull request's head commit,
the latest run of each workflow. Its state is `none` (no runs), `pending`
(a run not completed), `failure` (a run failed, timed out or failed to
start) or `success`; cancelled, skipped and neutral runs are not failures,
and a failure is reported only once every run has finished. `github.pr_ci_failed`
and `github.pr_ci_passed` are raised when the state turns to failure or success,
or is failure or success for a new head commit; the first read is a
baseline. Their actor is a bot; data: `repo`, `number`, `pr`, `sha`, and
for `github.pr_ci_failed` `failed: [{workflow, conclusion, url}]`. A run does not
update its pull request, so the poller also lists the GitHub workflow runs of every
configured repository with an open pull request (found by one `is:pr
is:open` search over all scopes), created since the cursor minus 6 hours and
updated since the cursor, and maps them to pull requests through the run's
`pull_requests` or, when empty (forks), `commits/{sha}/pulls`; webhooks
accept `workflow_run`. For `org/*` on a large organization this costs one
runs request per repository with an open pull request per pass, and the
search returns at most 1000 results: webhooks are preferable there.

GitHub authenticates with a token or a GitHub App (JWT, installation tokens
cached until shortly before expiry). Comments written by orc carry a marker
(`<workflow run>/<node>/<number>`, `core.NodeRunID`, also the ID of the node run's
job and subscription) in the body, so a replayed node run updates its
comment instead of posting a new one: a hidden `<!-- orc:... -->` tag on
GitHub, a last paragraph "orc" linking to `https://orc.invalid/<marker>`
on Jira (left out of the comment text). The sources record it in the
snapshot to tell orc's comments from the person's whose account orc may
use.

## 6. API and UI

`/api/` (HTTP Basic) lists workflow runs, their state, node runs, maps and job
transcripts, starts workflow runs (input validated against the workflow's
schema), terminates and interrupts them. Server-sent events push changes: `workflow run:<id>` for the graph and
`job:<id>` for agent transcripts (resumable with `Last-Event-ID`).

| Endpoint | What |
| --- | --- |
| `POST /api/workflow-runs` | start a workflow run `{workflow, input, subject}` |
| `GET /api/workflow-runs[?status=&workflow=&archived=1&tree=1&page=&size=]`, `GET /api/workflow-runs/{id}` | a page of root workflow runs as `{items, total}` (with attention, links and the title rendered from the workflow's `title`; most recently updated first; `page` from 1, default 1; `size` default 15, at most 100; `total` counts all roots matching `archived`; a bad `page` or `size` gives 400, a page past the end empty `items`; `archived` applies before paging and the tree is built only for the page); `?parent=<id>` returns all its children in the same shape and ignores `page` and `size`; one workflow run with state, node runs, maps, workflow |
| `POST /api/workflow-runs/{id}/terminate` | stop a running workflow run for good (section 3); the workflow run, 409 when it already ended |
| `POST /api/workflow-runs/{id}/interrupt` | stop a running workflow run through its `interrupted` route (section 3); the workflow run, 409 when it already ended |
| `GET /api/stream?topic=<t>&topic=<t>...[&after=<job>:<seq>]` | one SSE connection for several topics: `workflow_run:<id>`, `job:<id>`, `chats`, `chat:<id>` (one URL-encoded `topic` parameter per topic, at most 32; the set is fixed per connection). Each message is the SSE event `message` with `{topic, event, id?, data}`, `data` being the payload of that topic. For a job topic the stored events after `after=<job>:<seq>` (one parameter per job, split at the last colon, default 0) come first, then live ones without duplicates. 400 naming the cause for no topic, a malformed or unknown topic, more than 32 topics, a bad `after`, or a chat topic while chats are not served; a subscriber that falls behind ends the stream |
| `GET /api/jobs/{id}/events[?after=<seq>]` | the stored events of a job's transcript |
| `GET /api/workers` | workers, connected or not |
| `GET /api/plugins/ui` | plugin UI metadata: `version` and `links` (system, kind, label, icon path data) |
| `POST /api/workflow-runs/{id}/chats` `{node, text}` | send a message to the chat of an `agent` node (created by the first one, moved to the newest node run): 202 `{chat_id, job_id}` (400 without text or snapshot session, 409 while answering or with the worker offline) |
| `GET /api/workflow-runs/{id}/chats` | the chats of a workflow run with a message, one per node (newest change first) |
| `GET /api/chats/{id}` | a chat with its turns, `worker_connected`, `accepts_feedback`, `moves_to` |

The UI
(React; the graph is laid out by ELK and drawn as SVG) is built by Vite into `cmd/orc/dist` and
embedded only with the `embedfront` build tag (`make build`), so plain Go
builds and tests never need Node.

## 7. Side chats

A side chat is a one-off conversation with the agent of one node ("why
did you plan it like this?"), next to the workflow, not a node of it. A
node has one chat, created by its first message and listed in the workflow
run view. A message goes to the node's newest node run: the chat is moved
there when it is sent (number, job, snapshot, worker and workspace come from
that node run, the chat's own session is dropped) and the earlier replied
turns travel in the job's `history`. Chats
are only on running workflow runs: they need the run's workspace and the
agent's sessions, which go with the workflow run. When it ends, its chats are
history (readable, no new messages; the CP refuses them).

```mermaid
sequenceDiagram
  participant U as Human (UI)
  participant C as CP (chats)
  participant E as worker
  participant A as agent (fork)
  participant W as waiting workflow run
  Note over E: after every agent turn: session/fork, id = chat_session_id
  U->>C: message to the chat of plan
  C->>E: agent.chat job (not durable)
  E->>E: read-only snapshot of the workflow run's branches
  E->>A: first turn: fork chat_session_id, prompt
  A-->>U: answer (job events, transcript)
  U->>A: "OK, send it"
  A->>E: send_to_workflow(text)
  E->>C: Feedback
  C->>W: chat.feedback (inbox, router), if a wait takes it
  C-->>A: sent / refused
```

- **Snapshot per turn.** Right after every agent turn the worker forks the
  session (`session/fork`, an unstable ACP method; no prompt) and the node
  output carries the copy as `chat_session_id`. A chat forks that copy, so
  it sees exactly the node run it stands on, even after the workflow
  continued the session, and the workflow never sees the chat. Agents
  without `sessionTools.fork` leave no `chat_session_id`: no chat.
- **Turns** are `agent.chat` jobs (`chat/<chat>/<n>`) sent straight to the
  worker of the node run (the agent's transcripts live there): not durable, not in
  the job store; a disconnected worker fails the message at once (409), and a
  turn running when its worker disconnects or the CP restarts ends as an
  error (send it again). A
  turn without its own session forks (the first, or the first after a move) and
  carries the history; later turns load the chat's own session. The worker emits
  the user's message as the first job event, so the job transcript shows
  both sides. Chats and their turns are stored in `chats` (SQLite).
- **Files.** The chat works in `<workflow run>/chats/<chat>/`: a detached
  checkout of every repository of the run at the workflow run's branch as it
  is on the worker (pushed or not; the base for a repository without a
  branch), made once per chat, taking no lock of the workflow run's worktrees,
  never committed. The release of the workflow run removes it.
- **Feedback.** The chat agent has one MCP tool, `send_to_workflow(text)`;
  its description makes the agent agree on the exact text with the human
  and get an explicit OK before calling it (there is no button). The CP
  turns it into a directed event `chat.feedback` for the chat's workflow run
  (`data`: `text`, `chat_id`, `node`, `number`; actor: the human who created
  the chat; dedupe key per chat turn) and routes it like any event. A
  workflow takes it by listing it in a `wait`
  (`- { type: chat.feedback }`, with its own `match` if any). When no wait
  of the workflow run takes it, the tool returns an error and nothing is
  stored; the chat shows `accepts_feedback` either way.

## 8. Sandboxes and proxies

Sandboxed work (the goal: an agent with its tools, Docker included)
holds no credentials. It reaches named **proxies** (`anthropic`,
`openai`, `github`, ...) through `HTTPS_PROXY`, by the original URL of
the service; the worker's **entrance** decrypts the hosts a granted proxy
claims with a per-sandbox CA and sends every request through the **egress tunnel**
to the CP, which runs the proxy (a plugin's Go proxy or a `prepare` script) and adds its own credentials.

```
sandbox ── CONNECT host:443 (token) ──▶ driver (vsock / loopback) ──▶ worker entrance
                       token checked; granted host decrypted, any other tunnelled raw
worker ── gRPC EgressService.Forward (worker bearer token) ──▶ CP egress
CP: script proxy per proxy (orc.yaml proxies) ──▶ api.anthropic.com, github.com, ...
```

- **Drivers** (`core.SandboxDriver`) are interchangeable: `host` (a
  process of the worker's user, no entrance and no CA: the
  local mode, no isolation) and `firecracker` (a microVM per sandbox in a
  runner container; the host reaches it only over vsock, `orc-sandboxd`
  inside forwards the entrance and tool server ports and runs commands). A driver moves
  connections and runs commands; it knows nothing of HTTP or tokens.
- **Gateways are a decorator.** `worker.GatewayDriver`
  (`core.GatewaySandboxes`) wraps any driver: the sandboxes it creates
  serve the entrance (fixed port `core.EntrancePort`, tunnelled to the CP) and the worker's own
  tool server (`orc`: the MCP server of the result collector, not a proxy); they are `core.Sandbox` like any other, and nothing reaches
  into a sandbox but through that interface.
- **Sandbox per sandbox owner.** The sandbox owner is the workflow run whose
  ID names the sandbox: the run itself, or for a child of a `map` with
  `sandbox: parent` the owner of its parent (`SandboxRunID`, carried on the
  job). `worker.WorkflowRunSandboxes` creates the owner's sandbox on the first
  agent or chat job of any run on it; their jobs share it, each with a grant
  of its own, the dispatcher sends them to the worker that holds it, and the
  owner's `workspace.release` (its end, after its children) destroys it. At start the worker calls the driver's `Recover`: `host`
  destroys everything; `firecracker` stops leftover VMs and keeps the
  sandboxes (disks), which `Attach` re-opens on first use.
- **Images.** A job carries its resolved image (`Job.image`; empty keeps the
  sandbox's). Workers register their image names (`Register.images`); the
  dispatcher's `choose` and `checkWorker` skip or fail workers lacking it. The
  firecracker driver records a sandbox's image in its `image` file and boots on
  that one; `core.ImageSwitcher.SwitchImage` changes it, and the boot init
  clears the overlay when `orc.image` differs from `/data/image`. The pool
  orders switches: a switch waits until no lease is held, new leases queue
  behind it, and a shared lease (child with `sandbox: parent`) never switches.
- **Caches.** A job carries its `sandbox.caches` (`Job.caches`, at most
  `core.MaxCaches`). The firecracker driver's pool (`cachepool.go`) keeps sparse
  ext4 **cache disks** in `<root>/cache-pool`; `Create` takes one per name and
  records the **lease** in the sandbox directory's `caches` file (written before
  the disk leaves the idle state), `Wake` adds each as a runner volume and a
  drive after `vdb`, and the boot mounts it at `/cache/<name>`. Absolute paths
  are bound by the guest before dockerd; `~` and relative ones by the worker on
  every job (`workspace/cachemount.go`), unmounted before a worktree goes.
  `core.CacheSwitcher` adds a cache by a cold restart, ordered by the pool like an
  image switch. The release job carries the run's final status (`Job.outcome`):
  `core.CacheReleaser.ReleaseCaches` returns disks only after success, a
  verified cleanup (`dockerclean.go` for `/var/lib/docker`), a clean guest
  shutdown and a filled share of at most `core.CacheFullPercent`; anything else,
  and `Destroy`, discards them. `Recover` deletes disks without a valid lease.
- **The pool.** `WorkflowRunSandboxes` also bounds the awake sandboxes. A job
  takes a lease in its context (`BeginJob`); a sandbox with a lease is awake,
  and for `sandbox.sleep_after` after the last one. Then it sleeps
  (`core.Sleeper`: `stop` keeps vdb, `hibernate` also a memory snapshot). A job
  needing a sleeping sandbox waits in a FIFO queue for one of
  `sandbox.max_running` slots, emitting the `sandbox` event (`waiting`,
  `waking`); a chat job takes the same path, so chat wakes a sleeping sandbox.
  The disk guard (`sandbox.min_free_disk`, `core.ErrNoDiskSpace`) declines a
  create or wake, which stays queued and retries; a hibernate becomes a stop.
  A sandbox's ID is a hash of its owner's workflow run ID, and it is kept while any running workflow run has that owner. When a worker connects its
  registration lists the kept sandbox IDs; the control plane answers with those
  whose workflow run is not running, and the worker destroys them (orphan
  cleanup). A release the worker missed is cleaned up the same way.
- **Isolation is the driver's.** `host` has none on purpose (its
  commands run as the worker's user, with its environment: a `file://`
  `git_url` or the user's git credentials still work there); a local
  driver confining commands to their sandbox's directory (bubblewrap or
  Landlock) is planned. The workspace lives inside the sandbox, so the
  interface needs no host mounts.
- **Grants.** A sandbox's proxies and tool server take only the tokens it granted
  (`Grant(access)`, until `Revoke`): a random token per job's commands,
  carrying the job it is for. The grant's `Env` is `HTTPS_PROXY` with the job's token, the CA variables and the merge of the `env`
  functions of the granted proxies: each returns constant variables
  (dummy credentials; a variable set twice, a script
  error or a timeout fails the grant naming the proxy); the caller passes it to
  the commands it means. The entrance answers 407 otherwise, so local
  processes cannot use the CP's credentials, and a
  job's token never reaches another job's tools.
- **Sandbox access.** What a job may reach is its `sandbox.access`: a map from proxy
  name to settings on the agent (worker.yaml), the workflow and the node. The CP
  renders the workflow's and node's part into the job's `params.access`; the
  worker merges the agent's under it (node over workflow over agent per name) and
  grants the result as `core.JobGrant{Access, Tools, Push, Repos}`;
  `Grants(gateway)` answers the gateway check. Without `sandbox.access` a job gets the
  git host plugin's proxy (`GitHostPlugin.GitProxy()`, never named in core) and
  the tool server. The daemon token (dockerd) acts only for proxies with `Daemon`, on hosts a
  running job is granted, with no job, push or settings. The sandbox side of a proxy (hosts, env, `Daemon`) comes from `SandboxPlugin.SandboxProxies` or the `env` script
  of a `sandbox.proxies` entry; a clash of names is a config error. The host
  driver gives plugin proxies no entrance and logs once that it does not enforce
  sandbox access.
- **The grant travels with each request.** A grant's `Access` (its job, the
  branches it may push to, the workspace's repositories and only the called
  proxy's settings) goes with every egress request through the tunnel; the worker
  vouches for it, sandbox tokens never reach the CP. A hand-written proxy reads
  the settings as `grant.access`.
- **Checks.** `orc validate` and start-up reject an unknown `sandbox.access` name,
  settings a plugin's `AccessPlugin.CheckAccess` rejects (templated values are
  skipped), a plugin that is not configured and, with `--worker`, a hand-written
  proxy without a `sandbox.proxies` entry. The dispatcher checks the rendered
  settings and that the chosen worker has the hand-written proxies.
- **Proxies** (`cp.ScriptProxy`, a `cp.Proxy`): a `proxies.<name>` entry has
  a `url` and a `prepare` script, compiled at start (`internal/script`, goja) into
  one runtime per proxy behind a mutex. For each request the script sees `req`
  (method, path, query, headers; path and headers settable, no body), the
  grant's `access`, `secret(ref)` (a value of an `env:`, `opconnect:`, `op:`, `bwserve:` or `bwcli:` ref, cached),
  `refuse(msg)`, `git.pushRefs(req)` and the functions plugins contribute
  (`Contribution.ScriptFunctions`, `github.token()`), then the request goes to
  `url`. Only the script's own JavaScript is bounded (2 seconds); every Go
  helper gets the request's context with a 30-second deadline. A refusal is
  a 403, a script error or helper timeout a 502 naming the proxy. The git
  push policy (repositories, push branches, read only access) is such a
  script: `git.pushRefs` reads the ref update commands at the start of the
  body, which stays a stream, and the script refuses the whole push unless
  every ref is a branch both of the access and of its list. Agents' and
  chats' grants are read only. The CP's branch delete rule is not derived
  from a proxy: it is `plugins.github.delete_branches`.
- **Plugin proxies.** A plugin may contribute proxies (`Contribution.Proxies`,
  `cp.Proxy`); the CP serves them next to the `proxies` entries (a hand-written name equal to a plugin's is a config error). `anthropic` and `openai` add the key and rewrite the target, `github` enforces the git smart HTTP rules and the grant (`github.read`, `github.push`), `github/actions` allows the read-only job log paths, `oci/<registry>` is read-only with a token from the registry's 401 challenge (it claims the host of the registry's `url`). The jira plugin's
  proxy `jira` allows only the requests of the `jira.read` and `jira.write`
  tools and adds the Basic credentials; the tools enforce the scope
  in the worker. Listing `jira` in `sandbox.proxies` exposes the allowed requests
  to the sandbox without those rules.
- **Unknown proxies.** A worker sends the names of its proxies (`WorkerInfo.Proxies`:
  `sandbox.proxies` and the proxies its plugin tools read, such as
  the proxy `github/actions` of `plugins.github` and the proxy `jira` of `plugins.jira`) when it connects; the CP rejects one that names
  a proxy it has not. `orc dev` and `orc validate --config ... --worker ...` check the same.
- **Tunnel.** One gRPC stream per HTTP exchange, bodies in chunks both
  ways (git packs, streamed model answers). The egress client has its
  own connection, so `orc sandbox run` needs no worker registration.
- Not yet: snapshots of a ready VM, egress allowlists for the VM's own
  network (it has NAT for `docker pull`), scoping a grant's proxies (a
  check's grant also reaches the model APIs). With the `host` driver an
  worker restart destroys the sandboxes and with them the workspaces: the next
  job of the workflow run clones again from the remote (what was pushed
  survives; agent sessions inside the sandbox do not, so `continue` loses
  affinity). The `firecracker` driver keeps them.

## 9. Decisions worth knowing

- **DBOS fork.** DBOS on SQLite has no LISTEN/NOTIFY and upstream wakes
  `Recv` from a 1 s poller. `go.mod` replaces it with
  `github.com/glothriel/dbos-transact-golang` (branch
  `orch/local-recv-wakeup`, based on v1.10.0), where `Send` wakes local
  waiters immediately and `dbos.poll_interval` sets the poller. Drop the
  `replace` once this is upstream.
- **Pinned DBOS identity.** `ApplicationVersion` (`orc-v1`) and `ExecutorID`
  (`orc`) are fixed; the DBOS default (hash of the binary) would orphan
  running workflow runs after every rebuild. Renaming `orc.RunWorkflowRun` has the
  same effect.
- **Step errors are data.** A step stores `{out, err}`, so a replay sees the
  same error and DBOS never retries a step on its own. A replay that diverges
  from the journal (a changed workflow or node type) is
  `ErrNondeterminism`; the workflow run can still finish and notify its parent.
- **Templates.** One fresh goja runtime per render; `eval`, `Date.now` and
  `Math.random` throw. YAML aliases are rejected.
- **SQLite.** One `orc.db` (WAL, one connection, embedded migrations) plus
  DBOS's `dbos.db`, both in `data_dir` and both `synchronous=FULL`: a commit
  costs an fsync, and a power loss drops fewer committed transactions.
- **Config.** Secrets only as refs (`env:NAME`, `opconnect:...`, `op:...`, `bwserve:...`, `bwcli:...`), resolved at use through a cached store; relative
  paths are relative to the config file; unknown keys are errors.
- **Deployments live outside this repository** (for example
  `../configs/<name>/`) and are checked with `orc validate --config`; orc's
  tests only use `examples/` and their own fixtures.
- **Polling bounds.** A first poll looks 2 minutes back (no backfill). Jira
  polls use a relative JQL bound, because absolute dates are interpreted in
  the Jira user's time zone.
