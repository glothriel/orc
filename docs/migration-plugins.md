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

## Jira

The top-level `jira:` key moves under `plugins:`, with the same keys:

```yaml
# before
jira:
  base_url: https://acme.atlassian.net
  email_env: JIRA_EMAIL
  token_env: JIRA_TOKEN

# after
plugins:
  jira:
    base_url: https://acme.atlassian.net
    email_env: JIRA_EMAIL
    token_env: JIRA_TOKEN
```

`projects.yaml` in the workflows directory is no longer read specially: orc loads it as a workflow file, so a leftover `projects.yaml` is a validation error. Move its content to `plugins.jira.projects`, then delete the file:

```yaml
# before: workflows/projects.yaml
SHOP: [acme/shop, acme/shop-web]
API: [acme/api]

# after: orc.yaml
plugins:
  jira:
    projects:
      SHOP: [acme/shop, acme/shop-web]
      API: [acme/api]
```

Each repository is `org/name` or `org/*`; any other pattern is a config error. `repos.catalog` exists when a plugin with a git host (`plugins.github`) and `plugins.jira` are both configured, and an unknown project is the error `project "X" is not in plugins.jira.projects`. `jira.comment` exists only when `plugins.jira` is configured. The workflow hash no longer covers `projects.yaml`, so new workflow runs of every workflow start with a new hash.

## Checklist

Every breaking change of this release:

| Change | Where |
| --- | --- |
| `slack:` becomes `plugins.slack` | [Slack](#slack) |
| `github:` becomes `plugins.github` | [GitHub](#github) |
| `jira:` becomes `plugins.jira` | [Jira](#jira) |
| `projects.yaml` becomes `plugins.jira.projects` | [Jira](#jira) |
| egress kind and service name `github-actions` become `github:actions` | [GitHub](#github) |
| egress `git` takes its upstream from a git host, `git_host` selects it | [GitHub](#github) |
| `github.*`, `jira.comment`, `slack.*` node types exist only when their plugin is configured | each section |
