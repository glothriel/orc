# `github.labels`

Runs in the control plane: removes and adds labels on an existing issue or pull request. Removal can match a prefix, so a workflow can show its stage as one label of a group.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `issue` | string `org/repo#N`, `github:org/repo#N`, `#N` or a number | exactly one of `issue`/`pr` | yes | the issue or pull request; a bare number uses the workspace's only writable repository |
| `pr` | same as `issue` | exactly one of `issue`/`pr` | yes | same as `issue`; both resolve the same way |
| `add` | string or list of strings | at least one of `add`/`remove` | yes | labels to add; GitHub creates labels missing in the repository |
| `remove` | string or list of strings | at least one of `add`/`remove` | yes | labels to remove; an entry ending in `*` removes every label with that prefix |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `labels`, the final label names of the target, `error`.

## Pitfalls

- `remove` is applied before `add`: a label in both lists ends up present.
- `*` is only allowed as the last character (`orc:stage:*`); the match is case-sensitive and a bare `*` removes every label. `orc validate` reports other placements.
- Idempotent: adding a present label and removing a missing one are not errors, so a repeated run changes nothing. An empty rendered list is a no-op.
- An unknown target fails the node.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: github-labels-example
nodes:
  stage:
    type: github.labels
    issue: "{{input.subject}}"
    remove: "orc:stage:*"
    add: ["orc:stage:review"]
    on: { done: done, failed: done }
  done: { type: end }
```
