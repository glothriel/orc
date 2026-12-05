# `git.rebase`

Runs on an edge: squashes the branch's own work (commits and uncommitted changes) into one commit with `message` and rebases it onto `origin/<onto>`.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `onto` | string | required | yes | branch of the remote to rebase onto, without `origin/` |
| `message` | string | required | yes | message of the one resulting commit |

## Ports

| Port | Meaning |
|---|---|
| `up-to-date` | already one commit with this message on top of `onto`, or no own work (the branch is reset to `onto`); nothing rewritten |
| `rebased` | the branch was rewritten and must be pushed with `force: true` |
| `conflict` | the rebase stopped; the conflicted files are in the working tree and listed in `.orc/conflicts.md` |
| `failed` | the job could not run, for workflow run `origin/<onto>` does not exist |

## Output

`nodes.<id>`: `sha` (the head), `conflicts` (list of conflicted files, empty unless `conflict`), `error`.

## Pitfalls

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
