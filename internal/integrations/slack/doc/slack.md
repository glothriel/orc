The `plugins.slack` section of `orc.yaml` (control plane) gives orc the nodes `slack.reply`, `slack.create_thread` and `slack.react` and the events of Slack threads. A ping of the orc bot starts a workflow run whose subject is the thread; while a workflow run waits, every message of the thread reaches it without a further ping. It runs on the CP only and uses the Events API (webhooks, no Socket Mode, no polling).

## 1. Create the Slack app

1. Create an app (api.slack.com/apps) in your workspace and add a bot user.
2. Under OAuth & Permissions add these bot token scopes:
   - `app_mentions:read`: pings of the bot;
   - `channels:history`, `groups:history`: messages of threads in public and private channels;
   - `chat:write`: the `slack.reply` and `slack.create_thread` nodes;
   - `reactions:write`: the `slack.react` node;
   - `users:read` and `users:read.email`: the e-mail of a sender (actor login and the `users` allowlist).
3. Install the app and copy the bot token (`xoxb-...`). Copy the signing secret from Basic Information.
4. Invite the bot to the channels it should serve.
5. Export both, for example `SLACK_BOT_TOKEN` and `SLACK_SIGNING_SECRET`.

## 2. Events URL

Under Event Subscriptions enable events, set the request URL to:

`https://<your-orc-host>/hooks/slack`

and subscribe the bot to `app_mention`, `message.channels` and `message.groups`. orc verifies the signature (`X-Slack-Signature`, at most 5 minutes old; a bad one gets 401) and answers Slack's `url_verification` challenge. The CP serves `/hooks/` on `listen.http` without HTTP Basic. Only a message of a thread or an `app_mention` is read; other channel chatter is dropped.

## 3. Configure orc.yaml

```yaml
plugins:
  slack:
    bot_token: "env:SLACK_BOT_TOKEN"
    signing_secret: "env:SLACK_SIGNING_SECRET"
    channels: [C0123456789]
    users: [alice@acme.com]
```

Slack is a [plugin](../../plugins.md). The `slack.*` nodes exist only when `plugins.slack` is configured; without it validation reports `unknown type "slack.reply"` and that the plugin is not configured.

Every key is in the [config reference](../config/orc.plugins.slack.md). Notes:

- `bot_token` and `signing_secret` are [refs](../../configuration.md#secret-refs), resolved when used: the bot token on each request, the signing secret on each webhook.
- A set `users` list denies a user whose e-mail cannot be resolved.

An unset list allows all. Both lists apply to the trigger and to thread messages: others emit no event and are left out of `history`.

## 4. Threads and events

The subject is `slack:<channel id>:<thread ts>`; a top-level message is the root of its own thread. `slack.thread_started` is emitted once per thread, for the first message mentioning the bot, so a ping inside a thread already started is an ordinary message. A thread read for the first time emits events only for messages of the last 10 minutes, so an old ping starts nothing. See [events](../events/README.md#slack) for the types and data. The subject links to the thread in the UI and the API.

## 5. Example

```yaml
version: 1
name: slack-helper
trigger:
  on: slack.thread_started
nodes:
  hello:
    type: slack.reply
    as: orchestrator
    body: "On it: {{input.event.data.text}}"
    on: { done: wait-message, failed: done }
  wait-message:
    type: wait
    event:
      - type: slack.thread_message_added
        match: { subject: "{{input.subject}}", author: humans }
    batch: { max: 20, quiet: 5s, max_delay: 30s }
    timeout: 1h
    on: { slack.thread_message_added: answer, timeout: done }
  answer:
    type: slack.reply
    body: "You said: {{nodes.wait-message.events.map(e => e.data.text).join(' / ')}}"
    on: { done: wait-message, failed: done }
  done: { type: end }
```

The starting event is `input.event`; a waited message is `nodes.<wait id>`. The `wait` must match `subject` to its thread, or it takes messages of other threads. The `slack.reply` node does not wake the `wait` on orc's own messages: a bot's message is a bot actor, which `author: humans` skips. `batch` makes one wake-up take the messages sent in a burst (until 5s pass without one, at most 30s after the first, at most 20), so the reply answers them once; `nodes.wait-message.events` lists them, oldest first. See [wait](../nodes/wait.md).

See [events](../events/README.md) and [troubleshooting](../../configuration.md#troubleshooting).
