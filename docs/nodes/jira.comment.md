# `jira.comment`

Runs in the control plane: writes a comment on a Jira issue, or updates the one this node run already wrote. Registered only when `orc.yaml` configures Jira.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `issue` | string (`ABC-1`) | the workflow run's `jira:KEY` subject | yes | the issue to comment on |
| `body` | string | required | yes | comment text |
| `as` | string | none | yes | a role name; the comment starts with the banner `> **orc** · <as>` |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `url`, `id` of the comment, `error`.

## Pitfalls

- Without `issue` the workflow run must have been started with a `jira:KEY` subject (a Jira trigger does that); otherwise the node errors.
- Like `github.comment`, it is idempotent per node run: a loop writes a new comment on each pass.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: jira-comment-example
nodes:
  comment:
    type: jira.comment
    issue: "{{input.issue}}"
    as: orchestrator
    body: "The change is ready."
    on: { done: done, failed: done }
  done: { type: end }
```
