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

## GitHub

The top-level `github:` key moves under `plugins:`, with the same keys:

```yaml
# before
github:
  token_env: GITHUB_TOKEN
  repos: [acme/api]

# after
plugins:
  github:
    token_env: GITHUB_TOKEN
    repos: [acme/api]
```

The egress kind `github-actions` is now `github:actions`, and so is the egress service name the `github.ci-logs` capability reads:

```yaml
# before
egress:
  github-actions:
    kind: github-actions

# after
egress:
  github:actions:
    kind: github:actions
```

The old kind is an unknown-kind error that lists the valid kinds. If you named the entry `github-actions`, rename it to `github:actions`: the capability reads the egress service of that name.

An egress entry of kind `git` takes its upstream, token and default `repos` from the git host, which is `plugins.github`. With one plugin that has a git host, the entry needs no change; with none or several, set `git_host: <plugin name>`:

```yaml
egress:
  git:
    kind: git
    git_host: github
    push_branches: ["orc/*"]
```

Node types, source, differ, subjects and labels are unchanged. `github.*` node types exist only when `plugins.github` is configured.
