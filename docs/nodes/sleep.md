# `sleep`

Runs in the control plane: waits durably until a time or for a duration, then leaves through `done`. The wait survives control plane restarts.

## Keys

Exactly one of `until` and `duration`; there is no default.

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `until` | RFC 3339 time | one of the two | yes | wakes at this time plus 30 s |
| `duration` | duration (`30s`, `2h`, `14d`) | one of the two | no | wakes after this long |

## Ports

`done` (and the optional `interrupted`).

## Output

`nodes.<id>.until`: the wake time, RFC 3339 UTC.

## Pitfalls

- An `until` that is not after the start of the node run (plus the 30 s margin) ends the node at once.
- A rendered `until` that is empty or not RFC 3339 is a node error.
- An interrupt cuts the wait short and takes `interrupted`.
- A cycle through a `sleep` needs no `budget`, like one through a [`wait`](wait.md).
- Not accepted: `workspace`.
