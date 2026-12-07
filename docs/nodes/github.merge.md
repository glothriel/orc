# `github.merge`

Runs in the control plane: merges a pull request.

## Keys

| Key | Type | Required / default | Templated | Meaning |
|---|---|---|---|---|
| `pr` | string `org/repo#N`, `#N` or a number | required | yes | the pull request; a bare number uses the workspace's only writable repository |
| `method` | string (`squash`, `merge`, `rebase`) | the manifest's `merge`, then `squash` | yes | the merge method |

## Ports

`done` and `failed`.

## Output

`nodes.<id>`: `error` on a failure; otherwise empty.

## Pitfalls

- An already merged pull request is not an error: the node leaves through `done`.
- The default method comes from the target repository's [manifest](../manifest.md) (`merge`), not from the repository settings.
- Branch protection, required reviews and failing checks refuse the merge: the node leaves through `failed`.
- A bare number needs the workspace to have exactly one writable repository (`repo` with no writable `repos` entry, or a single writable `repos` entry); with none or several, write `org/repo#N`. `repo` plus a writable `repos` entry is two writable repositories: no default.
- It does not accept `workspace`.
- `interrupted`/`terminate`: a started merge finishes.

## Example

```yaml
version: 1
name: github-merge-example
nodes:
  merge:
    type: github.merge
    pr: "acme/app#{{input.pr}}"
    method: squash
    on: { done: done, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
```
