# Events

Events are how the outside world (GitHub, Jira, Slack, a human in a side chat) moves
workflows. An event can **start a workflow run** (`trigger` in the
[workflow](workflows.md#trigger)) or **wake a `wait` node**
([nodes/wait.md](nodes/wait.md)). Internals: [ARCHITECTURE.md](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md).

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
- Setup: [integrations/github.md](integrations/github.md) and
  [integrations/jira.md](integrations/jira.md) (webhooks, `bot_login`,
  `repos`, JQL); `poll_interval` is in [configuration.md](configuration.md).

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
  Jira labels carry no actor. Only added labels produce events (GitHub:
  `github.pr_label_added`, `github.issue_label_added`; Jira has `jira.label_removed` too).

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
| `workflow run` | Only on directed events (`chat.feedback`). |

A **bot** actor is an account that is a bot: GitHub type `Bot`, the
configured `bot_login`, or Jira's `bot_account_id`; **and** every comment that
carries orc's own marker, so orc's comments never wake a wait for humans even
when orc posts with a person's token.

## Event types

Every event type starts with the name of the plugin that emits it, `<plugin>.<event>`, flat like `jira.label_added`; `chat.feedback` is the only one of the control plane itself. A workflow that names another type is rejected when it is loaded.

### GitHub pull requests

`subject` is `github:<repo>#<number>`. Every one has `data.repo` (`org/name`),
`data.number` and `data.pr` (`org/name#12`) besides what is listed.

| Type | When | Extra `data` | Actor |
| --- | --- | --- | --- |
| `github.pr_label_added` | a label appears | `label` | who added it (see above) |
| `github.pr_review_submitted` | a non-pending review is submitted | `review_id`, `state` (`APPROVED`, `CHANGES_REQUESTED`, `COMMENTED`, ...), `body`, `comments`: `[{path, line, body}]` | the reviewer |
| `github.pr_comment_added` | a new comment | `comment_id`, `body` | the author (bot if orc wrote it) |
| `github.pr_merged` | merged | none | who merged it |
| `github.pr_closed` | closed without merging | none | none |
| `github.pr_ci_failed` | CI turned to failure, or is failure for a new head commit | `sha`, `failed`: `[{workflow, conclusion, url}]` | bot |
| `github.pr_ci_passed` | CI turned to success, or is success for a new head commit | `sha` | bot |
| `github.pr_conflicted` | an open PR got a merge conflict with its base (`mergeable_state` `dirty`), once per head commit | `sha` | bot |

CI means the latest GitHub workflow run of each GitHub workflow on the head commit.
The state is `pending` while a run has not completed; a failure (failed, timed
out, failed to start) is reported only once **every** run has finished;
cancelled, skipped and neutral runs are not failures. The first read of CI is
a baseline. The poller also checks GitHub workflow runs of open pull requests (the
token needs `actions: read`); the capability [`github.ci-logs`](capabilities/github.ci-logs.md) gives an agent the logs of the `failed` runs; on a large `org/*` scope prefer webhooks.

A push to the base branch does not update a pull request, so the poller also
reads every open pull request once per pass (one `GET /pulls/{n}` each, which
counts against the rate limit) and re-reads those whose mergeable state is
`dirty` or `unknown` until resolved; clean ones cause no further reads.

### GitHub issues

`subject` is `github:<repo>#<number>`. `data` always has `repo`, `number`,
`issue` (`org/name#3`), `title` and `description` (the issue body).

| Type | Extra `data` | Actor |
| --- | --- | --- |
| `github.issue_label_added` | `label` | who added it (as `github.pr_label_added`) |
| `github.issue_comment_added` | `comment_id`, `body` | the author |
| `github.issue_closed` | none | who closed it (`closed_by` of the issue) |

`github.issue_closed` fires when an issue turns from open to closed between two
reads; the first read and a reopen emit nothing. The actor is a bot when it is
`bot_login`, a bot account, or when GitHub names no closer, so
`author: humans` never matches an orc-made close. A close by a person's
token is a human close, even one orc causes (a person merges a pull request
saying "closes #N").

### Jira

`subject` is `jira:<KEY>`. `data` always has `issue` (the key), `summary` and
`description`.

| Type | Extra `data` | Actor |
| --- | --- | --- |
| `jira.label_added` | `label` | none |
| `jira.label_removed` | `label` | none |
| `jira.status_changed` | `from`, `to` (status names) | none |
| `jira.comment_added` | `comment_id`, `body` | the author (bot if `bot_account_id` or orc's comment) |

### Slack

`subject` is `slack:<channel id>:<thread ts>`. `data` always has `channel`,
`thread_ts`, `ts`, `text`, `user` and `email`. The actor login is the e-mail,
else the user id; a bot's message is a bot actor. Setup:
[integrations/slack.md](integrations/slack.md); there is no poller, events
arrive by webhook only.

| Type | Extra `data` | Actor |
| --- | --- | --- |
| `slack.thread_started` | `history`: the messages before the starting one, empty for a top-level ping (`ts`, `user`, `email`, `text`, `bot`) | the author of the first message mentioning the bot |
| `slack.thread_message_added` | none | the author, for every message of the thread, including the one that started it |

`slack.thread_started` is emitted once per thread; a later ping in that thread
is only a `slack.thread_message_added`. The `channels` and `users` allowlists
apply to both types.

### `chat.feedback`

Raised inside orc when a human agreed feedback text with the agent of a
[side chat](workflows.md#side-chats) and the agent sent it. It is a
**directed** event: it carries the `workflow run`, only that workflow run's waits can
take it, and it starts no workflow run through a `trigger`. `data`: `text`,
`chat_id`, `node`, `number`; actor: the human who opened the chat. If no
`wait` of the workflow run accepts it when sent, the chat agent gets an error and
nothing is stored.

## The cron fire

A workflow with `trigger.cron` starts a workflow run at each fire of the
expression. This is not a recorded event and no `wait` or `trigger.on` can
take it (`cron.fired` is not an event type for them); it is the shape of
`input.event`:

| Field | Meaning |
| --- | --- |
| `type` | `cron.fired`. |
| `data.scheduled_at` | The fire time, RFC 3339 in UTC. |

`input.subject` is `cron:<workflow>`. The workflow run id is
`<workflow>/cron:<workflow>/<8 hex of sha256(scheduled_at)>`, so several
control plane instances start one workflow run per fire. A schedule applies
after a control plane restart when it changed.

## `match`

`match` appears in `trigger.match` and in each entry of a `wait`'s `event`
list. It is a mapping; the event must satisfy **every** key.

| Key | Compared with |
| --- | --- |
| `author` | `humans`: the actor is neither a bot nor untrusted (GitHub: see [trusted authors](integrations/github.md#trusted-authors)). Any other value: equals `actor.login`, even for an untrusted actor. |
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
[workflows.md](workflows.md#interrupt)). The router handles an event in this order:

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

See [`examples/interrupt.yaml`](../examples/interrupt.yaml).

## Events and `wait`

`wait` subscribes to a list of types, each with its own `match`, takes **one**
event and leaves through the port named after the event's type (or `timeout`,
or `interrupted`). The event is the output of the wait, read in later expressions as
`nodes.<wait id>` (e.g. `nodes.w.data.pr`).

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
