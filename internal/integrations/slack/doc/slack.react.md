## Pitfalls

- Idempotent: adding a reaction the bot already has and removing one it does not have are `done`; a retry repeats the effect safely.
- An unknown message or emoji, or a missing scope, leaves through `failed` with the error in `nodes.<id>.error`.
- Only the reactions of the bot are touched.
- It does not accept `workspace` or `sandbox`.
- `interrupted`/`terminate`: a started effect finishes.

## Example

```yaml
version: 1
name: slack-react-example
trigger: { on: slack.thread_started }
nodes:
  seen:
    type: slack.react
    message: "C0123456789:1700000000.000100"
    add: eyes
    on: { done: finish, failed: finish }
  finish:
    type: slack.react
    message: "C0123456789:1700000000.000100"
    remove: eyes
    add: white_check_mark
    on: { done: done, failed: done }
  done: { type: end }
```
