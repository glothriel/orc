# `github.branch.delete`

Runs in the control plane: deletes a branch of a repository, with the CP's GitHub token.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `repo` | string `org/repo` | required | yes | the repository |
| `branch` | string | required | yes | the branch to delete |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `error` on a failure; otherwise empty.

## The `delete_branches` rule

The node deletes a branch only if the repository is in `plugins.github.repos` and the branch is listed in `plugins.github.delete_branches` (a name, or `prefix/*`). With an empty list the node always fails. Nothing else is special: no branch name is protected except by being absent from `delete_branches`, so a default branch stays safe while it is not listed.

Otherwise the node leaves through `failed` and sends nothing to GitHub. This holds for a branch that does not exist too.

## Pitfalls

- An allowed branch that does not exist leaves through `done`.
- A branch or repository that is not allowed leaves through `failed` with `error`.
- Deleting the branch of an open pull request closes that pull request; close it first with [`github.close`](github.close.md) when it needs a comment.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started deletion finishes.

## Example

A cleanup route: when the workflow run fails or is interrupted, the branch is deleted.

```yaml
version: 1
name: github-branch-delete-example
nodes:
  merge:
    type: github.merge
    pr: "acme/app#{{input.pr}}"
    on: { done: done, failed: cleanup, interrupted: cleanup }
  cleanup:
    type: github.branch.delete
    repo: acme/app
    branch: "orc/issue-{{input.issue}}"
    on: { done: bad, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
