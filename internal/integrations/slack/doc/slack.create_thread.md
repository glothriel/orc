## Pitfalls

- A Slack error fails the node run through `failed`.
- Idempotent per node run: a retry finds the message already posted (it looks at the latest top-level messages of the channel); a loop posts a new thread on each pass.
- The workflow run keeps its own subject; to wait for replies, `wait` on `slack.thread_message_added` and match `subject` to `slack:{{nodes.<id>.thread}}`.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: slack-create-thread-example
trigger: { on: github.pr_merged }
nodes:
  open:
    type: slack.create_thread
    channel: C0123456789
    body: "A pull request needs a look."
    on: { done: say, failed: done }
  say:
    type: slack.reply
    thread: "{{nodes.open.thread}}"
    body: "Waiting for reviewers."
    on: { done: done, failed: done }
  done: { type: end }
```
