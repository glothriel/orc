# `wait`

Runs in the control plane: waits for a domain event (a pull request merged, a label added, a comment, ...) delivered by a webhook or a poller, and leaves through the port named after the event type.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `event` | non-empty list of `{type, match}` | required | yes | the events that end the wait; `type` is required and unique within the list, `match` (optional mapping) filters. See [../events.md](../events.md) for types and the `match` syntax |
| `timeout` | duration (`30s`, `2h`, `14d`) | none: waits for ever | no | adds the port `timeout` |

There is no node-level `match`: give each event its own.

## Ports

One port per `type` in `event`, named like the type (`pr.merged`; write it as a key in `on`), plus `timeout` when `timeout` is set.

## Output

`nodes.<id>`: the event that ended the wait: `type`, `subject`, `actor`, `data` (the payload, e.g. `nodes.merged.data.pr`), `dedupe_key` and `at`. Empty on `timeout`.

## Pitfalls

- `timeout` is a type of its own port: `event.type` may not be `timeout`, and it needs a connected route; without `timeout` the wait can last for ever (until `interrupt` or `terminate`).
- Which events does a wait see? Events that arrive **while the workflow run is waiting here** and, on its first node run, those since the previous node began; on a later node run, those since this node's previous node run ended. Events that came during other nodes are not lost and are not stale-dropped either: more than one event at the same time (several in one poll or webhook) stay pending, and the next wait takes the earliest pending event it accepts.
- An event that no wait accepted (a `resume` label while the workflow run waited for something else) is not pending. Only a later node run of a wait whose window holds it can still take it.
- `match` values are templates and a list accepts any of its values; `author: humans` means not a bot. A key the event does not have does not match.
- Port names with dots are legal YAML keys: `on: { pr.merged: done }`.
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
      - { type: pr.merged, match: { repo: acme/app, author: humans } }
      - { type: pr.closed, match: { repo: acme/app } }
    on: { pr.merged: done, pr.closed: bad, timeout: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```

## Pattern: react to a merge conflict

Wait for `pr.merged`, `pr.closed` and `pr.conflicted` together; on a conflict run `git.sync-base`, let an `agent` resolve, `check`, `git.push` and go back to the same wait. The loop passes through the wait, so only the agent/check cycle needs a `budget`; when it runs out, the workflow run ends `failed`. An approving review is not in the list, so it does not leave the wait. See [`examples/pr-wait.yaml`](../../examples/pr-wait.yaml).
