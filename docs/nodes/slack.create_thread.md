# `slack.create_thread`

Runs in the control plane: posts a message as the first message of a new Slack thread in a channel, at most once per node run. Use it when a workflow run was not started by Slack (for example by GitHub) and wants to talk in a thread. Registered only when `orc.yaml` configures Slack.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `channel` | string (channel id) | required | yes | the channel to post into; the bot must be a member |
| `body` | string | required | yes | message text (Slack mrkdwn, not converted from Markdown) |
| `as` | string | none | yes | a role name; the message starts with the banner `*orc* · <as>` |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `thread` (`<channel id>:<thread ts>`, the value of `thread` of `slack.reply`), `id` (thread ts), `url` (link to the thread), `error`.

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
