# `jira.labels`

Runs in the control plane: adds and removes labels of a Jira issue. Registered only when `orc.yaml` configures Jira. Unlike the [`jira.write`](../capabilities/jira.write.md) tools, it has no `orc:*` restriction: a workflow may manage labels such as `orc:working`.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `issue` | string (`ABC-1`) | the workflow run's `jira:KEY` subject | yes | the issue |
| `add` | string or list | none | yes | labels to add |
| `remove` | string or list | none | yes | labels to remove; an entry ending in `*` removes every label with that prefix |

At least one of `add` and `remove` is required. `*` is only allowed as the last character. A label in `add` is not removed by `remove`.

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `labels`, the labels of the issue after the change.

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
