## Pitfalls

- Without `thread` the workflow run must have a `discord:` subject (a Discord trigger does that); otherwise the node errors.
- A Discord error fails the node run through `failed`.
- A message over 2000 characters (banner, body and marker line counted) is posted as a `body.md` attachment, or split into several messages if the bot may not attach files; see [Discord](../plugins/discord.md#6-long-messages).
- Idempotent per node run: a retry returns the message already posted (it looks at the last 100 messages of the thread); a loop posts a new message on each pass.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: discord-reply-example
trigger: { on: discord.thread_started }
nodes:
  reply:
    type: discord.reply
    as: orchestrator
    body: "The change is ready."
    on: { done: done, failed: done }
  done: { type: end }
```
