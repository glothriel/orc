# `git.sync-base`

Runs on an edge: merges `origin/<base>` into the workspace branch, where `<base>` is the `base` of the repository's [manifest](../manifest.md) (or its default branch). The base stays in the branch's history.

## Keys

None besides the common keys (`type`, `on`, `set`, `budget`, `workspace`).

## Ports

| Port | Meaning |
|---|---|
| `up-to-date` | the base is already in the branch |
| `merged` | the base was merged and committed |
| `conflict` | the merge stopped with conflicts left in the working tree, listed in `.orc/conflicts.md` |
| `failed` | the job could not run |

## Output

`nodes.<id>`: `conflicts` (list of conflicted files), `error`.

## Pitfalls

- The base comes from the manifest, not from a key; to rebase onto another branch use [`git.rebase`](git.rebase.md).
- After `conflict` the merge is left in progress: let an `agent` resolve the files, then `git.push` commits the merge (it commits when a merge is pending). Do not loop back into `git.sync-base` to finish the merge: it starts a new merge instead of continuing the one in progress.
- A merge adds a merge commit, so the branch is not rewritten and a plain push (no `force`) is enough.
- Works on the only writable repository.
- `interrupted`/`terminate`: the job is cancelled; a merge in progress stays in the worktree.

## Example

```yaml
version: 1
name: git-sync-base-example
workspace: { repo: acme/app, branch: bot/sync }
defaults: { on: { failed: bad } }
nodes:
  sync:
    type: git.sync-base
    on: { up-to-date: done, merged: done, conflict: resolve }
  resolve:
    type: agent
    prompt: "Resolve the merge conflicts listed in .orc/conflicts.md."
    on: { done: push }
  push:
    type: git.push
    message: "Merge the base"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
