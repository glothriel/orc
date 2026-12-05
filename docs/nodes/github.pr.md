# `github.pr`

Runs in the control plane: creates the pull request of a branch, or updates the open one.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `title` | string | the head branch | yes | pull request title |
| `body` | string | empty | yes | pull request description |
| `labels` | string or list of strings | none | yes | labels to set; must render to a string or a list of strings |
| `repo` | string `org/repo` | `workspace.repo` | yes | the repository |
| `head` | string | `workspace.branch` | yes | the branch to merge |
| `base` | string | `workspace.from`, then the manifest `base`, then the default branch | yes | the branch to merge into |

`repo` and `head` are required, as attributes or through the workspace. `workspace` is accepted.

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `pr` (number), `url`, `repo`, `base`, `error`.

## Pitfalls

- The branch must already be pushed: the node does not push. Put an `agent` (it pushes its changes) or [`git.push`](git.push.md) before it.
- It is idempotent: an open pull request from `head` is updated, not duplicated, so a loop that comes back here is safe.
- `base` defaults come from the target repository's manifest, read from the central manifests or `.orc/repo.yaml`; with none it is the repository's default branch.
- With a multi-repository workspace `repo` and `head` have no default (they come from the first repository only when it is the writable one); set them.
- `interrupted`/`terminate`: an effect already started finishes (the node run is durable); nothing is cut short.

## Example

```yaml
version: 1
name: github-pr-example
workspace: { repo: acme/app, branch: bot/feature }
defaults: { on: { failed: bad } }
nodes:
  pr:
    type: github.pr
    title: "Feature for {{input.issue}}"
    body: "Opened by orc."
    labels: [orc]
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
