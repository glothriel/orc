Events are how the outside world (GitHub, Jira, Slack, Discord, a human in a side chat) moves
workflows. An event can **start a workflow run** (`trigger` in the
[workflow](../../workflows.md#trigger)) or **wake a `wait` node**
([`wait`](../nodes/wait.md)). Internals: [ARCHITECTURE.md](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md).

The events of a plugin are on its own page.

## Sources: webhooks and pollers

```
webhook ─┐
         ├─> reconcile queue -> fetch the entity -> diff with the last snapshot -> events -> router
poller ──┘
```

- A **webhook** only says "this pull request / issue changed". The CP then
  fetches the entity and **diffs** it against its last snapshot. Events are
  computed from the diff, not taken from the webhook payload, so they look
  the same from a webhook or a poller.
- A **poller** reads the configured repositories and Jira projects every
  `poll_interval` and queues what changed. Without any webhook everything
  still works, only slower; a dropped webhook loses nothing.
- Setup: [the github plugin](../plugins/github.md) and
  [the jira plugin](../plugins/jira.md) (webhooks, `bot_login`,
  `repos`, JQL); `poll_interval` is in [configuration.md](../../configuration.md).

Consequences of diffing:

- The **first read** of an entity is a baseline: no review, comment, state or
  CI events, except that **labels present then count as added**. Everything
  that already existed is not replayed.
- Several changes between two reads give several events at once.
- Each event has a **dedupe key** (comment or review id, label plus snapshot
  time, head commit, ...), so one change is delivered once.
- GitHub labels carry **who added them last**, read from the issue's
  `labeled` events (orc's own labels come from the bot). A label with no such
  event (renamed since, or listed late: an entity updated within the last
  minute is looked up again up to 3 times, a second apart) has an empty
  actor: not a bot, so `author: humans` accepts it, but no login list does.
  Jira labels carry no actor. A label removed from a GitHub issue gives
  `github.issue_label_removed`, with who removed it last, read from the
  issue's `unlabeled` events (none: an empty actor; a removal by orc is a bot's).
  Removing a label of a pull request gives `github.pr_label_removed` the same
  way, and Jira has `jira.label_removed`. Because events come from diffing two reads, a label
  removed and added again between two polls produces no event.

## The event

In a `wait` output (`nodes.<wait id>`) an event is:

| Field | Meaning |
| --- | --- |
| `type` | One of the types below. |
| `subject` | The entity: `github:org/repo#12`, `jira:ABC-1`. |
| `actor` | `{ login, bot }`, who caused it. |
| `data` | Type-specific payload (below). |
| `dedupe_key` | Unique per change. |
| `at` | When orc saw it (snapshot time). |
| `workflow run` | Only on directed events (`chat.feedback`, `async.finished`). |

A **bot** actor is an account that is a bot: GitHub type `Bot`, the
configured `bot_login`, or Jira's `bot_account_id`; **and** every comment that
carries orc's own marker, so orc's comments never wake a wait for humans even
when orc posts with a person's token.
## Event type names

Every event type starts with the name of the plugin that emits it, `<plugin>.<event>`, flat like `jira.label_added`; `chat.feedback` and `async.finished` are the only ones of the control plane itself, and `cron.fired` is not an event type a workflow can name (see its page). A workflow that names another type is rejected when it is loaded. The types are listed above, by the plugin or the core that defines them.

## `match`

`match` appears in `trigger.match` and in each entry of a `wait`'s `event`
list. It is a mapping; the event must satisfy **every** key.

| Key | Compared with |
| --- | --- |
| `author` | `humans`: the actor is neither a bot nor untrusted (GitHub: see [trusted authors](../plugins/github.md#trusted-authors)). Any other value: equals `actor.login`, even for an untrusted actor. |
| `subject` | the event `subject` (e.g. `jira:ABC-1`). |
| anything else | `data.<key>`. A key the event does not have **does not match**. |

- A **list** accepts any of its elements:
  `match: { label: [agent, bot], repo: ["org/api", "org/web"] }`.
- Values are compared by their JSON form (`12` equals `12.0`; `"12"` is not
  `12`).
- Values may be templates: in `wait` with the full scope (`vars`, `nodes`,
  ...), in `trigger.match` with only `event`.
- There is no negation or regular expression; filter further in a `script`
  node after the `wait`.

```yaml
trigger:
  on: jira.label_added
  match: { label: agent, author: humans }
```

## Events and `interrupt`

A workflow may list events in a top-level `interrupt` (see
[workflows.md](../../workflows.md#interrupt)). The router handles an event in this order:

1. **Interrupts.** For each workflow whose `interrupt.event` has an entry of
   the event's type whose `match` fits, every running workflow run of that
   workflow **with the event's subject** is interrupted, as by
   `orc interrupt`: the node run in progress leaves through `interrupted`.
   The event is recorded as the cause (type, subject, dedupe key, actor).
2. **Subscriptions.** The event goes to the waits of the other workflow runs.
   A workflow run it interrupted gets nothing, so the interrupt wins over a
   `wait` on the same event: it is neither pending nor consumed.
3. **Triggers.**

Only the latest loaded version of a workflow decides. A directed event
(`chat.feedback`) interrupts nothing, and an already ended workflow run is
skipped. If interrupting fails, the event is routed again later.

The actor is filtered only by `match`, with no default: `author: humans` skips
closes by orc's bot token. A close that orc causes through a person's token
(a person merges a pull request saying "closes #N") counts as a human close.

```yaml
interrupt:
  event:
    - { type: github.issue_closed, match: { author: humans } }
```

See [`examples/interrupt.yaml`](../../../examples/interrupt.yaml).

## Events and `wait`

`wait` subscribes to a list of types, each with its own `match`, takes **one**
event and leaves through the port named after the event's type (or `timeout`,
or `interrupted`). The event is the output of the wait, read in later expressions as
`nodes.<wait id>` (e.g. `nodes.w.data.pr`). With `batch` a wait takes several events of one entry at once; see [reference/nodes/wait.md](../nodes/wait.md#batch).

```yaml
wait-review:
  type: wait
  event:
    - { type: github.pr_review_submitted, match: { pr: "{{vars.pr}}", author: humans } }
    - { type: github.pr_merged, match: { pr: "{{vars.pr}}" } }
    - { type: chat.feedback }
  timeout: 14d
  on: { github.pr_review_submitted: verdict, github.pr_merged: done, chat.feedback: replan, timeout: remind }
```

Which events a `wait` sees:

- **Window.** A wait accepts events observed since the start of its own
  window. On its **first node run** that is the start of the *previous node*, so
  a human who reacts quickly is not missed. On a **later node run of the same
  wait** it is the end of that node's previous node run: an event that arrived
  while the workflow run was busy between two node runs is still taken; one the
  previous node run did not accept is not. A different wait's window is not
  inherited: events from before are not taken by a first node run.
- **Once.** An event a workflow run already consumed is never delivered to it
  again, and the event that triggered a workflow run counts as consumed.
- **Pending events.** A wait takes one event. Others its subscription
  accepted meanwhile (several in one poll, queued while orc was down) are not
  dropped: they stay **pending** for the workflow run, and the next waits take
  the earliest pending event they accept before subscribing. Pending events
  go when taken or when the workflow run ends. An event no wait accepted (a label
  added while the workflow run waited for something else) is *not* pending; only a
  later node run whose window includes it can take it. Example: a pull request
  approved and merged in one poll: the wait takes the approval, a script
  ignores it, the wait runs again and takes the pending merge.
- **Directed events** (`chat.feedback`) reach only their workflow run.
- A type may appear once per `wait`, and `timeout` cannot be a type.
