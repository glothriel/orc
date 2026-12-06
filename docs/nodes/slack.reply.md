# `slack.reply`

Runs in the control plane: posts a message into a Slack thread, at most once per node run. Registered only when `orc.yaml` configures Slack.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `thread` | string (`<channel id>:<thread ts>`) | the workflow run's `slack:` subject | yes | the thread to post into; the `slack:` prefix is optional |
| `body` | string | required | yes | message text (Slack mrkdwn, not converted from Markdown) |
| `as` | string | none | yes | a role name; the message starts with the banner `*orc* · <as>` |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `id` (message ts), `url` (link to the thread), `error`.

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
