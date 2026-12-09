# Node reference

A workflow is a graph of nodes. Each page below describes one node type: what it does and where it runs, its keys, its ports, its output and its pitfalls, with an example that passes `orc validate`.

Where a node runs matters: **CP** nodes run in the control plane, **edge** nodes send a job to an edge and run in the workflow run's workspace (a git worktree, in a sandbox). See [ARCHITECTURE.md](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md) for the internals.

| Type | Runs on | Ports | What it does |
|---|---|---|---|
| [`agent`](agent.md) | edge | verdicts or `done`, `failed` | runs a coding agent turn |
| [`check`](check.md) | edge | `pass`, `fail`, `failed` | runs the manifest's `validate` or `setup` commands, or one command |
| [`end`](end.md) | CP | none | ends the workflow run |
| [`git.push`](git.push.md) | edge | `done`, `failed` | commits what is left and pushes the branch |
| [`git.rebase`](git.rebase.md) | edge | `up-to-date`, `rebased`, `conflict`, `failed` | squashes the branch's own work into one commit on top of a remote branch |
| [`git.sync-base`](git.sync-base.md) | edge | `up-to-date`, `merged`, `conflict`, `failed` | merges the manifest base branch into the branch |
| [`github.branch.delete`](github.branch.delete.md) | CP | `done`, `failed` | deletes a branch `plugins.github.delete_branches` allows |
| [`github.close`](github.close.md) | CP | `done`, `failed` | closes a pull request or an issue, with an optional comment |
| [`github.comment`](github.comment.md) | CP | `done`, `failed` | comments on a pull request |
| [`github.labels`](github.labels.md) | CP | `done`, `failed` | adds and removes labels (with prefix removal) on an issue or pull request |
| [`github.merge`](github.merge.md) | CP | `done`, `failed` | merges a pull request |
| [`github.pr`](github.pr.md) | CP | `done`, `failed` | creates or updates the pull request of a branch |
| [`jira.comment`](jira.comment.md) | CP | `done`, `failed` | comments on a Jira issue |
| [`jira.fields`](jira.fields.md) | CP | `done`, `failed` | sets fields of a Jira issue |
| [`jira.issue`](jira.issue.md) | CP | `done`, `failed` | reads a Jira issue with its comments |
| [`jira.labels`](jira.labels.md) | CP | `done`, `failed` | adds and removes labels (with prefix removal) on a Jira issue |
| [`jira.search`](jira.search.md) | CP | `done`, `failed` | searches Jira issues with JQL |
| [`map`](map.md) | CP | `done`, `failed`, `invalid` | runs a sub-workflow per element of a list, optionally as a DAG |
| [`repos.catalog`](repos.catalog.md) | CP | `done`, `failed` | lists the repositories of a project with their manifests |
| [`script`](script.md) | CP | the keys of `on`, `failed` | runs a JavaScript function body and picks the port |
| [`slack.reply`](slack.reply.md) | CP | `done`, `failed` | replies in a Slack thread |
| [`slack.create_thread`](slack.create_thread.md) | CP | `done`, `failed` | starts a Slack thread in a channel |
| [`wait`](wait.md) | CP | one per event type, `timeout` | waits for a domain event |

`github.*` and `repos.catalog` exist only when `orc.yaml` configures GitHub, `jira.*` only when it configures Jira, `slack.reply` and `slack.create_thread` only when it configures Slack.

## Common to every node

- **Keys.** `type` (required), `on` (port to node id), `set` (templated updates of `vars`, applied when the node leaves), `budget` (name of an entry of `budgets`, adds the port `exhausted`) and `workspace` (a per-node override; refused by CP nodes except `github.pr`). Details in [../workflows.md](../workflows.md).
- **Ports.** Every port must be connected in `on` or in `defaults.on`. `failed` is a port, so a workflow decides what a failure means.
- **`interrupted`.** Every node that has ports also has the optional port `interrupted`: after `orc interrupt <id>`, the interrupt button, or an event listed in the workflow's [`interrupt`](../workflows.md#interrupt) (such as `github.issue_closed`), the node run in progress leaves through it. Unconnected, it ends the workflow run `interrupted`. Nodes that do not wait (`script`, `github.*`, `jira.*`, `slack.reply`, `slack.create_thread`, `repos.catalog`) finish their work first; a running `agent`, `check` or `git.*` job is cancelled; a `wait` is cut short; a `map` starts no more items and waits for its children, which are interrupted too. `end` has no ports, so it has no `interrupted`.
- **`orc terminate <id>`** stops the workflow run for good from the outside, whatever node it is in: no port is taken, running jobs are cancelled, the children of a `map` are terminated.
- **Output.** What a node returns is available to later nodes as `nodes.<id>`, always the **last node run's** output.
- **Templates.** Keys marked "templated" take `{{...}}` expressions with the scope `input`, `vars`, `nodes.<id>`, `failure`.
- **Workspace.** Edge nodes and `github.pr` use the workflow's `workspace` merged with the node's. `github.*` read `repo`, `branch` and `from` from it as defaults.
