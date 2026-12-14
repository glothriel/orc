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
