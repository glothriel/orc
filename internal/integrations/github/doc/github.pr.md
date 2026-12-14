`repo` and `head` are required, as attributes or through the workspace. `workspace` is accepted.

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
