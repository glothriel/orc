## Pitfalls

- A Discord error fails the node run through `failed`.
- A body over 2000 characters is handled as in [`discord.reply`](discord.reply.md#pitfalls).
- Idempotent per node run: a retry finds the message already posted (it looks at the last 100 messages of the channel) and its thread; a loop posts a new thread on each pass.
- The workflow run keeps its own subject; to wait for replies, `wait` on `discord.thread_message_added` and match `subject` to `discord:{{nodes.<id>.thread}}`.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: discord-create-thread-example
trigger: { on: github.pr_merged }
nodes:
  open:
    type: discord.create_thread
    channel: "234567890123456789"
    body: "A pull request needs a look."
    on: { done: say, failed: done }
  say:
    type: discord.reply
    thread: "{{nodes.open.thread}}"
    body: "Waiting for reviewers."
    on: { done: done, failed: done }
  done: { type: end }
```
