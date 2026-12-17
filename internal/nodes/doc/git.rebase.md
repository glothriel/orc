## Pitfalls

- The job uses the `light` concurrency pool; the node has no `concurrency_pool` key.
- A rewritten branch needs [`git.push`](git.push.md) with `force: true`.
- After `conflict`, route to an `agent` that resolves the files, then back to the **same** `git.rebase` node: it notices the rebase in progress, stages everything and continues (`rebased`, or `conflict` once more). Without a `budget` on the loop validation rejects the cycle; put one on the resolving agent.
- The history is squashed: every own commit melts into one with `message`. That is the purpose, but it loses the individual commits.
- If the own commits cancel out (the net change is empty) the branch is reset to `onto` and the port is `up-to-date`.
- Unlike [`git.sync-base`](git.sync-base.md) it never keeps the base's merge in the history.
- Works on the only writable repository.
- `interrupted`/`terminate`: the job is cancelled; a rebase in progress stays in the worktree and the next node run continues it.

## Example

```yaml
version: 1
name: git-rebase-example
workspace: { repo: acme/app, branch: bot/rebase }
budgets: { resolve: { max: 3 } }
defaults: { on: { failed: bad, exhausted: bad } }
nodes:
  rebase:
    type: git.rebase
    onto: main
    message: "Change for {{input.issue}}"
    on: { up-to-date: done, rebased: push, conflict: resolve }
  resolve:
    type: agent
    budget: resolve
    prompt: "Resolve the conflicts listed in .orc/conflicts.md and keep both sides' intent."
    on: { done: rebase }
  push:
    type: git.push
    force: true
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
