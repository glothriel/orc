## Pitfalls

- Idempotent: adding a reaction the bot already has and removing one it does not have are `done`; a retry repeats the effect safely.
- An unknown message (code 10008), an unknown emoji or a missing permission leaves through `failed` with the error in `nodes.<id>.error`.
- Only the reactions of the bot are touched.
- It does not accept `workspace` or `sandbox`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: discord-react-example
trigger: { on: discord.thread_started }
nodes:
  seen:
    type: discord.react
    message: "123456789012345678:223456789012345678"
    add: "👀"
    on: { done: finish, failed: finish }
  finish:
    type: discord.react
    message: "123456789012345678:223456789012345678"
    remove: "👀"
    add: "✅"
    on: { done: done, failed: done }
  done: { type: end }
```
