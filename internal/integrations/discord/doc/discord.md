The `plugins.discord` section of `orc.yaml` (control plane) gives orc the nodes `discord.reply`, `discord.create_thread` and `discord.react` and the events of Discord threads. A message that mentions the orc bot starts a workflow run whose subject is the thread; while a workflow run waits, every message of the thread reaches it without a further mention. It runs on the CP only.

Discord does not push channel messages to a webhook. The CP holds one connection to the Discord Gateway (Discord's websocket API) and reads the messages it delivers; there is no URL to expose and no signing secret. A poll every 60 seconds refetches the threads that waiting workflow runs name.

## 1. Create the application and the bot

1. Create an application in the Discord Developer Portal and add a bot to it (Bot page).
2. Under Bot, enable the **Message Content** privileged intent. The connection also uses the Guilds and Guild Messages intents, which need no switch. Without Message Content Discord returns empty text for messages that do not mention the bot; orc skips them, so threads are not followed.
3. Copy the bot token and export it, for example `DISCORD_BOT_TOKEN`.
4. Invite the bot to the server (OAuth2, URL generator, scope `bot`) with these permissions:
   - View Channels and Read Message History: read channels and threads;
   - Add Reactions: the `discord.react` node (adding needs Read Message History too);
   - Send Messages and Send Messages in Threads: post;
   - Create Public Threads: open a thread on a message that mentions the bot and for `discord.create_thread`;
   - Attach Files: post a long body as a `body.md` attachment (without it orc splits the body into several messages).
5. Copy the IDs of the server (guild) and, if you want to limit them, of channels and users (Developer Mode in Discord's settings, right click, Copy ID).

## 2. Configure orc.yaml

```yaml
plugins:
  discord:
    bot_token: "env:DISCORD_BOT_TOKEN"
    guilds: ["123456789012345678"]
    channels: ["234567890123456789"]
    users: ["345678901234567890"]
```

Discord is a [plugin](../../plugins.md). The `discord.*` nodes exist only when `plugins.discord` is configured; without it validation reports `unknown type "discord.reply"` and that the plugin is not configured.

Every key is in the [config reference](../config/orc.plugins.discord.md). Notes:

- `bot_token` is a [ref](../../configuration.md#secret-refs). A token the CP cannot resolve is an error naming `plugins.discord.bot_token`.
- An empty `guilds` list is a config error.
- `channels` are allowed by the parent channel of a thread.

An unset `channels` or `users` allows all. Both apply to the trigger and to thread messages: others emit no event and are left out of `history`.

## 3. Flow

- A message mentioning the bot in an allowed channel, outside a thread, makes orc open a thread on that message and read it. A message mentioning the bot inside a thread uses that thread. Any message of a thread of an allowed channel is read, so a thread that exists already keeps reaching waiting workflow runs.
- The Gateway connection resumes after a drop where Discord allows it and otherwise reconnects with backoff. A fatal close (a bad token, intents not enabled) stops the listener and is logged.
- The CP reads each thread through REST, so the bot must be able to read its history.

## 4. Catch-up limit

On start and after every reconnect that could not resume, orc reads through REST the active threads of each allowed guild and the latest messages of each allowed text channel. So a restart loses no message in an active thread. A mention in a channel is picked up only if it is younger than 10 minutes (the window of the differ, which treats older messages of a first read as a baseline): an older mention that arrived while orc was down starts nothing. Archived threads are not read until a new message reopens them.

## 5. Threads and events

The subject is `discord:<guild id>:<thread id>` and links to `https://discord.com/channels/<guild id>/<thread id>`. The node key `thread` is `<guild id>:<thread id>`. `discord.thread_started` is emitted once per thread, for the first message mentioning the bot; a later mention is an ordinary message. A thread read for the first time emits events only for messages of the last 10 minutes. See [events](../events/README.md#discord) for the types and data.

## 6. Long messages

Discord limits a message to 2000 characters; the limit counts the role banner, the body and the line `-# orc:<marker>` that orc appends to the first message of a node run to find it again on a retry. A longer body is posted as an attachment `body.md` with a short lead-in message. If Discord refuses the attachment (the bot lacks Attach Files), the body is split into several messages on line boundaries. For `discord.reply` the output `id` is the first message; for `discord.create_thread` it is the thread id.

A rate limit (HTTP 429) is retried after the delay Discord names; any other API error fails the node through `failed`. The marker is searched in the last 100 messages of the thread (channel for `discord.create_thread`), enough for a retry right after the first attempt.

## 7. Example

```yaml
version: 1
name: discord-helper
trigger:
  on: discord.thread_started
nodes:
  hello:
    type: discord.reply
    as: orchestrator
    body: "On it: {{input.event.data.text}}"
    on: { done: wait-message, failed: done }
  wait-message:
    type: wait
    event:
      - type: discord.thread_message_added
        match: { subject: "{{input.subject}}", author: humans }
    batch: { max: 20, quiet: 5s, max_delay: 30s }
    timeout: 1h
    on: { discord.thread_message_added: answer, timeout: done }
  answer:
    type: discord.reply
    body: "You said: {{nodes.wait-message.events.map(e => e.data.text).join(' / ')}}"
    on: { done: wait-message, failed: done }
  done: { type: end }
```

The `wait` must match `subject` to its thread. orc's own messages are bot actors, which `author: humans` skips. `batch` makes one wake-up take the messages sent in a burst (until 5s pass without one, at most 30s after the first, at most 20), so the reply answers them once; `nodes.wait-message.events` lists them, oldest first. See [wait](../nodes/wait.md).

See [events](../events/README.md) and [troubleshooting](../../configuration.md#troubleshooting).
