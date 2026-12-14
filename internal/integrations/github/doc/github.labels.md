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
