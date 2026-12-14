## Pitfalls

- Without `thread` the workflow run must have a `slack:` subject (a Slack trigger does that); otherwise the node errors.
- A Slack error fails the node run through `failed`.
- Idempotent per node run: a retry returns the message already posted; a loop posts a new message on each pass.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: slack-reply-example
trigger: { on: slack.thread_started }
nodes:
  reply:
    type: slack.reply
    as: orchestrator
    body: "The change is ready."
    on: { done: done, failed: done }
  done: { type: end }
```
