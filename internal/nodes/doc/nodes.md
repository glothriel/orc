A workflow is a graph of nodes. Each node type has a page that describes one node type: what it does and where it runs, its keys, its ports, its output and its pitfalls, with an example that passes `orc validate`.

Where a node runs matters: **control plane** nodes run in the control plane, **worker** nodes send a job to a worker and run in the workflow run's workspace (a git worktree, in a sandbox). See [ARCHITECTURE.md](https://github.com/glothriel/orc/blob/master/ARCHITECTURE.md) for the internals.

`github.*` exist only when `orc.yaml` configures GitHub, `jira.*` only when it configures Jira, `slack.reply`, `slack.create_thread` and `slack.react` only when it configures Slack, `discord.reply`, `discord.create_thread` and `discord.react` only when it configures Discord.

## Common to every node

- **Keys.** `type` (required), `on` (port to node id), `set` (templated updates of `vars`, applied when the node leaves), `budget` (name of an entry of `budgets`, adds the port `exhausted`) and `workspace` (a per-node override; refused by CP nodes except `github.pr`). Details in [workflows](../../workflows.md).
- **Ports.** Every port must be connected in `on` or in `defaults.on`. `failed` is a port, so a workflow decides what a failure means.
- **`interrupted`.** Every node that has ports also has the optional port `interrupted`: after `orc interrupt <id>`, the interrupt button, or an event listed in the workflow's [`interrupt`](../../workflows.md#interrupt) (such as `github.issue_closed`), the node run in progress leaves through it. Unconnected, it ends the workflow run `interrupted`. Nodes that do not wait (`script`, `github.*`, `jira.*`, `slack.reply`, `slack.create_thread`, `slack.react`, `discord.reply`, `discord.create_thread`, `discord.react`) finish their work first; a running `agent`, `shell` or `git.*` job is cancelled; a `wait` is cut short; a `map` starts no more items and waits for its children, which are interrupted too. `end` has no ports, so it has no `interrupted`.
- **`orc terminate <id>`** stops the workflow run for good from the outside, whatever node it is in: no port is taken, running jobs are cancelled, the children of a `map` are terminated.
- **Output.** What a node returns is available to later nodes as `nodes.<id>`, always the **last node run's** output.
- **Templates.** Keys marked "templated" take `{{...}}` expressions with the scope `input`, `vars`, `nodes.<id>`, `failure`.
- **Workspace.** Worker nodes and `github.pr` use the workflow's `workspace` merged with the node's. `github.*` read `repo`, `branch` and `from` from it as defaults.
- **Concurrency pool.** The worker limits the jobs it runs at once per concurrency pool. `shell` and `agent` jobs use the pool named by their `concurrency_pool` key, else `heavy`. The jobs of `git.sync-base`, `git.rebase`, `git.push` and `git.tag`, and the `workspace.release` job of the control plane, always use `light`; those nodes have no `concurrency_pool` key.
