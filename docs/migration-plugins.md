# Migrating to plugins

GitHub, Jira and Slack become plugins, configured under `plugins:` in `orc.yaml`. The changes are breaking: there are no aliases, and the old keys are config errors. This page is not part of the navigation; it is linked from the release notes.

## Slack

The top-level `slack:` key moves under `plugins:`, with the same keys:

```yaml
# before
slack:
  bot_token_env: SLACK_BOT_TOKEN
  signing_secret_env: SLACK_SIGNING_SECRET

# after
plugins:
  slack:
    bot_token_env: SLACK_BOT_TOKEN
    signing_secret_env: SLACK_SIGNING_SECRET
```

`slack.reply` and `slack.create_thread` exist only when `plugins.slack` is configured. Environment variables are unchanged.
