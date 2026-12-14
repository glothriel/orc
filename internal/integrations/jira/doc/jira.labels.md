Unlike the tools of the capability `jira.write`, it has no `orc:*` restriction: a workflow may manage labels such as `orc:working`. A label in `add` is not removed by `remove`; `*` is only allowed as the last character of a `remove` entry.

## Pitfalls

- Without `issue` the workflow run must have been started with a `jira:KEY` subject; otherwise the node errors.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: jira-labels-example
nodes:
  label:
    type: jira.labels
    add: "orc:working"
    remove: ["orc:*"]
    on: { done: done, failed: done }
  done: { type: end }
```
