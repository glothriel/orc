# `wait`

Runs in the control plane: waits for a domain event (a pull request merged, a label added, a comment, ...) delivered by a webhook or a poller, and leaves through the port named after the event type. With only a `timeout` it is a durable timer: it waits that long and leaves through `timeout`. The wait survives control plane restarts.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `event` | list of `{type, match}` | optional; needed when `timeout` is absent | yes | the events that end the wait; `type` is required and unique within the list, `match` (optional mapping) filters. See [../events.md](../events.md) for types and the `match` syntax |
| `timeout` | duration (`30s`, `2h`, `14d`) or a template that renders to one | none: waits for ever | yes | adds the port `timeout`. A static value is checked at load; a template is rendered when the node run starts and an empty or invalid result fails the node. A value of 0 or less leaves through `timeout` at once |

There is no node-level `match`: give each event its own.

## Ports

One port per `type` in `event`, named like the type (`github.pr_merged`; write it as a key in `on`), plus `timeout` when `timeout` is set.

## Output

`nodes.<id>`: the event that ended the wait: `type`, `subject`, `actor`, `data` (the payload, e.g. `nodes.merged.data.pr`), `dedupe_key` and `at`. Empty on `timeout`.

## Pitfalls

- `timeout` is a type of its own port: `event.type` may not be `timeout`, and it needs a connected route; without `timeout` the wait can last for ever (until `interrupt` or `terminate`).
- Which events does a wait see? Events that arrive **while the workflow run is waiting here** and, on its first node run, those since the previous node began; on a later node run, those since this node's previous node run ended. Events that came during other nodes are not lost and are not stale-dropped either: more than one event at the same time (several in one poll or webhook) stay pending, and the next wait takes the earliest pending event it accepts.
- An event that no wait accepted (a `resume` label while the workflow run waited for something else) is not pending. Only a later node run of a wait whose window holds it can still take it.
- `match` values are templates and a list accepts any of its values; `author: humans` means not a bot. A key the event does not have does not match.
- With only a `timeout` (no `event`), the wait takes no events; only the timeout or an interrupt ends it. Neither `event` nor `timeout` fails validation.
- `now` (the start of the node run) makes a timeout computable: `Date.parse(x) - Date.parse(now)` in milliseconds, written as `'<n>ms'`.
- Port names with dots are legal YAML keys: `on: { github.pr_merged: done }`.
- A cycle through a `wait` needs no `budget`; a `wait` is what makes a loop wait for the outside world instead of spinning.
- Not accepted: `workspace`.
- `interrupted` (`orc interrupt`, the UI, or an event of the workflow's [`interrupt`](../workflows.md#interrupt)): the wait is cut short at once, pending events are kept; an event that interrupts the workflow run is not delivered to its waits. `terminate`: the subscription is removed.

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

An `agent` with `on: { limit: rest }` leaves through `limit` when the agent hits a usage limit. `rest` is a timer-only `wait` whose `timeout` is the time until `nodes.work.resets_at` (plus a margin), or a fixed duration when the reset time is unknown, and it goes back to the agent. A budget on the agent bounds the loop. See [`examples/limit-wait.yaml`](../../examples/limit-wait.yaml).

## Pattern: react to a merge conflict

Wait for `github.pr_merged`, `github.pr_closed` and `github.pr_conflicted` together; on a conflict run `git.sync-base`, let an `agent` resolve, `shell`, `git.push` and go back to the same wait. The loop passes through the wait, so only the agent/shell cycle needs a `budget`; when it runs out, the workflow run ends `failed`. An approving review is not in the list, so it does not leave the wait. See [`examples/pr-wait.yaml`](../../examples/pr-wait.yaml).
