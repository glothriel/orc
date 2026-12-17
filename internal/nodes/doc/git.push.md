## Pitfalls

- The job uses the `light` concurrency pool; the node has no `concurrency_pool` key.
- The push goes through the CP's `github` proxy, which allows only `refs/heads/<branch>` of the branches the job's grant names (see [GitHub](../plugins/github.md#sandbox-egress)). A branch it does not allow is refused and the node leaves through `failed`.
- After [`git.rebase`](git.rebase.md) returned `rebased` the branch was rewritten: set `force: true`, otherwise the push is rejected as non-fast-forward. Force is with lease, so a branch that moved on the remote in the meantime is not overwritten.
- It works on the only writable repository (else the only repository); with several writable ones, narrow the node's `workspace`.
- An `agent` already commits and pushes its own changes; `git.push` is for what is left, merges and rewritten branches.
- `interrupted`/`terminate`: the job is cancelled; a push already done stays done.

## Example

```yaml
version: 1
name: git-push-example
workspace: { repo: acme/app, branch: bot/push }
defaults: { on: { failed: bad } }
nodes:
  push:
    type: git.push
    message: "Update for {{input.issue}}"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
