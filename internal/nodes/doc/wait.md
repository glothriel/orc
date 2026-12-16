There is no node-level `match`: give each event its own. See [events](../events/README.md) for the types and the `match` syntax.

## Priority

With several `event` entries, `priority` on an entry decides which pending event the wait takes. It is an integer (negative allowed; default 0) or a template that gets the candidate event as `event` (plus `vars`, `input` and `nodes`) and renders to an integer.

```yaml
event:
  - { type: github.pr_merged, match: { pr: "{{input.pr}}" }, priority: 10 }
  - { type: github.pr_ci_failed, match: { pr: "{{input.pr}}" } }
```

Choice rule: among the events the wait accepts that are pending (the pending events of the run and the events in the inbox when the wait starts, taken together), the highest priority wins; a tie goes to the earliest `at`. Without any `priority` the choice is the earliest event, as before.

Failures: a static value that is not a whole number, or a string without `{{`, fails validation at load, with the line of the key. A template that renders to something that is not an integer fails the node run, and the error names the entry (its index and type). A string of digits counts as an integer.

Limits:

- There is no preemption: only events pending when the wait chooses are ordered. A live event that arrives with nothing pending is taken at once, and a higher-priority event that arrives in the `quiet` window of a [batch](#batch) is not preferred.
- Starvation: while higher-priority events keep coming, lower-priority events stay pending and are not taken.
- Stale events: a lower-priority event that lost stays pending; it is not dropped and a later wait can still take it, even if it is no longer relevant.

## Set

`set` on an `event` entry is a mapping of templates rendered with the taken event as `event` (plus `vars`, `input` and `nodes`) and merged into `vars` when the wait takes an event of that entry; entries that were not taken set nothing.

```yaml
event:
  - type: async.finished
    match: { node: qa }
    set: { qa_session: "{{event.data.session}}" }
```

`set` must be a mapping and is not allowed with `batch`; both fail validation at load. A template that fails to render leaves the wait through `failed`.

## Batch

Without `batch` a wait takes one event. With it, a wait that takes its first event also takes the other pending events of the same type (the same `event` entry), oldest `at` first, up to `max`.

| Key | Meaning |
|---|---|
| `max` | required positive integer: the most events of one batch |
| `quiet` | positive duration: after the first event, keep collecting until this long passes without an event of the entry |
| `max_delay` | positive duration, at least `quiet`: the longest collecting lasts after the first event |

`quiet` and `max_delay` are given together. Without them the wait takes what is pending at once. `batch` needs a non-empty `event`; unknown keys and non-static values fail validation at load.

- The batch ends when `quiet` passes, `max_delay` passes or `max` is reached, whichever is first.
- Only events of the batch's entry count for `quiet`; events of other entries that arrive meanwhile do not extend it and stay pending.
- Events beyond `max` stay pending for the next wait.
- `timeout` ends the wait only while no event was taken; after the first event `quiet` and `max_delay` decide.
- `interrupted` while collecting: no event is consumed, the collected ones stay pending.
- A control plane restart resumes collecting; the quiet window and the `max_delay` deadline are not reset.

## Pitfalls

- With `batch`, every event of the batch is consumed: a later wait does not see it. Read `nodes.<id>.events`, not only `nodes.<id>`, or the older events of the batch are ignored.
- A batch has the events of one type; a wait with several `event` entries takes the type of the event it chooses (the first one, or the one with the highest [`priority`](#priority)) and leaves other entries pending.
- `timeout` is a type of its own port: `event.type` may not be `timeout`, and it needs a connected route; without `timeout` the wait can last for ever (until `interrupt` or `terminate`).
- Which events does a wait see? Events that arrive **while the workflow run is waiting here** and, on its first node run, those since the previous node began; on a later node run, those since this node's previous node run ended. Events that came during other nodes are not lost and are not stale-dropped either: more than one event at the same time (several in one poll or webhook) stay pending, and the next wait takes the earliest pending event it accepts.
- An event that no wait accepted (a `resume` label while the workflow run waited for something else) is not pending. Only a later node run of a wait whose window holds it can still take it.
- `match` values are templates and a list accepts any of its values; `author: humans` means not a bot. A key the event does not have does not match.
- With only a `timeout` (no `event`), the wait takes no events; only the timeout or an interrupt ends it. Neither `event` nor `timeout` fails validation.
- `now` (the start of the node run) makes a timeout computable: `Date.parse(x) - Date.parse(now)` in milliseconds, written as `'<n>ms'`.
- Port names with dots are legal YAML keys: `on: { github.pr_merged: done }`.
- A cycle through a `wait` needs no `budget`; a `wait` is what makes a loop wait for the outside world instead of spinning.
- Not accepted: `workspace`.
- `interrupted` (`orc interrupt`, the UI, or an event of the workflow's [`interrupt`](../../workflows.md#interrupt)): the wait is cut short at once, pending events are kept; an event that interrupts the workflow run is not delivered to its waits. `terminate`: the subscription is removed.

## Example

```yaml
version: 1
name: wait-example
nodes:
  approval:
    type: wait
    timeout: 7d
    event:
      - { type: github.pr_merged, match: { repo: acme/app, author: humans } }
      - { type: github.pr_closed, match: { repo: acme/app } }
    on: { github.pr_merged: done, github.pr_closed: bad, timeout: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```

## Pattern: wait out a usage limit

An `agent` with `on: { limit: rest }` leaves through `limit` when the agent hits a usage limit. `rest` is a timer-only `wait` whose `timeout` is the time until `nodes.work.resets_at` (plus a margin), or a fixed duration when the reset time is unknown, and it goes back to the agent. A budget on the agent bounds the loop. See [`examples/limit-wait.yaml`](../../../examples/limit-wait.yaml).

## Pattern: chat loop

A `wait` with `batch` on the thread's messages, an `agent` that answers all of `nodes.<wait id>.events` at once, a reply node, and back to the same `wait`. A burst of messages is answered once instead of once per message, and a `timeout` ends the conversation. Slack and Discord examples: [slack](../plugins/slack.md#5-example), [discord](../plugins/discord.md#7-example).

```yaml
wait-message:
  type: wait
  event:
    - type: slack.thread_message_added
      match: { subject: "{{input.subject}}", author: humans }
  batch: { max: 20, quiet: 5s, max_delay: 30s }
  timeout: 1h
  on: { slack.thread_message_added: answer, timeout: done }
```

## Pattern: react to a merge conflict

Wait for `github.pr_merged`, `github.pr_closed` and `github.pr_conflicted` together; on a conflict run `git.sync-base`, let an `agent` resolve, `shell`, `git.push` and go back to the same wait. The loop passes through the wait, so only the agent/shell cycle needs a `budget`; when it runs out, the workflow run ends `failed`. An approving review is not in the list, so it does not leave the wait. See [`examples/pr-wait.yaml`](../../../examples/pr-wait.yaml).

## Pattern: rank events of a pull request

Wait for `github.pr_merged` and `github.pr_ci_failed` with `priority` on the merge, so a pending merge is taken before an older pending CI failure. See [`examples/pr-final.yaml`](../../../examples/pr-final.yaml) and the [limits](#priority).
