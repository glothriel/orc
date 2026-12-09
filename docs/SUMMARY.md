# Summary

<!-- Navigation of the documentation portal (mdBook, see book.toml). -->

[Quick start](quickstart.md)

# Setup

- [`orc dev`](setup/dev.md)
- [Control plane and edges](setup/cp-and-edges.md)
- [Sandboxes](setup/sandboxes.md)
- [Configuration](configuration.md)

# Integrations

- [GitHub](integrations/github.md)
- [Jira](integrations/jira.md)
- [Slack](integrations/slack.md)
- [Secret stores](integrations/secrets.md)
- [OCI registries](integrations/oci.md)
- [Plugins](plugins.md)
- [Model providers](integrations/models.md)

# Writing workflows

- [Workflows](workflows.md)
- [Nodes](nodes/README.md)
  - [`agent`](nodes/agent.md)
  - [`shell`](nodes/shell.md)
  - [`end`](nodes/end.md)
  - [`git.push`](nodes/git.push.md)
  - [`git.rebase`](nodes/git.rebase.md)
  - [`git.sync-base`](nodes/git.sync-base.md)
  - [`github.branch.delete`](nodes/github.branch.delete.md)
  - [`github.close`](nodes/github.close.md)
  - [`github.comment`](nodes/github.comment.md)
  - [`github.labels`](nodes/github.labels.md)
  - [`github.merge`](nodes/github.merge.md)
  - [`github.pr`](nodes/github.pr.md)
  - [`jira.comment`](nodes/jira.comment.md)
  - [`jira.fields`](nodes/jira.fields.md)
  - [`jira.issue`](nodes/jira.issue.md)
  - [`jira.labels`](nodes/jira.labels.md)
  - [`jira.search`](nodes/jira.search.md)
  - [`map`](nodes/map.md)
  - [`repos.catalog`](nodes/repos.catalog.md)
  - [`script`](nodes/script.md)
  - [`slack.reply`](nodes/slack.reply.md)
  - [`slack.create_thread`](nodes/slack.create_thread.md)
  - [`wait`](nodes/wait.md)
- [Capabilities](capabilities/README.md)
  - [`github.ci-logs`](capabilities/github.ci-logs.md)
  - [`jira.read`](capabilities/jira.read.md)
  - [`jira.write`](capabilities/jira.write.md)
- [Events](events.md)
- [Repository manifest](manifest.md)

# Migrations

- [v0.8.0: plugins](migrations/v0.8.0.md)
- [v0.9.0: proxies](migrations/v0.9.0.md)
- [v0.10.0: secret refs](migrations/v0.10.0.md)
- [v0.11.0: event names](migrations/v0.11.0.md)
- [v0.12.0: per-run workspace directory](migrations/v0.12.0.md)
- [v0.13.0: agent proxies](migrations/v0.13.0.md)
- [v0.14.0: sandbox egress](migrations/v0.14.0.md)

# Reference

- [Agent rules and glossary](agents.md)
