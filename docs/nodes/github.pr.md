# `github.pr`

Runs in the control plane: creates the pull request of a branch, or updates the open one.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `title` | string | the head branch | yes | pull request title |
| `body` | string | empty | yes | pull request description |
| `labels` | string or list of strings | none | yes | labels to set; must render to a string or a list of strings |
| `repo` | string `org/repo` | the workspace's only writable repository | yes | the repository |
| `head` | string | the branch of the workspace's only writable repository | yes | the branch to merge |
| `base` | string | the `from` of the workspace's only writable repository, then the manifest `base`, then the default branch | yes | the branch to merge into |

`repo` and `head` are required, as attributes or through the workspace. The workspace default is its only writable repository, whether written as `repo`/`branch`/`from` or as one writable entry of `repos`. `repo` plus a writable `repos` entry is two writable repositories, so there is no default. Read-only entries never give a default.

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `pr` (number), `url`, `repo`, `base`, `error`.

## Pitfalls

- The branch must already be pushed: the node does not push. Put an `agent` (it pushes its changes) or [`git.push`](git.push.md) before it.
- It is idempotent: an open pull request from `head` is updated, not duplicated, so a loop that comes back here is safe.
- `base` defaults come from the target repository's manifest, read from the central manifests or `.orc/repo.yaml`; with none it is the repository's default branch.
- With zero or several writable repositories `repo`, `head` and `base` have no default; set the attributes.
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

With a `repos` workspace, the only writable entry gives the defaults:

```yaml
version: 1
name: github-pr-repos-example
workspace:
  repos:
    - { repo: acme/app, branch: bot/feature, from: main }
    - acme/lib
defaults: { on: { failed: bad } }
nodes:
  pr:
    type: github.pr
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
```
