# `jira.fields`

Runs in the control plane: sets fields of a Jira issue. Registered only when `orc.yaml` configures Jira. It has no field allow-list: any field the account may edit can be set.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `issue` | string (`ABC-1`) | the workflow run's `jira:KEY` subject | yes | the issue |
| `fields` | map | required, not empty | yes | field id, or field name unique on the issue, to its value |

Rich-text fields (such as the description) take text; other fields take their JSON value.

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `fields`, the values set.

## Pitfalls

- A name that matches no field, or several, fails the node with the reason.
- Without `issue` the workflow run must have been started with a `jira:KEY` subject; otherwise the node errors.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: jira-fields-example
nodes:
  set:
    type: jira.fields
    fields:
      Story Points: 3
      description: "Estimated by orc."
    on: { done: done, failed: done }
  done: { type: end }
```
